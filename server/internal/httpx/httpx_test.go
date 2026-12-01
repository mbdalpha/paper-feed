package httpx_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/httpx"
)

var policy = httpx.Policy{Attempts: 3, BaseDelay: time.Second, RequestTimeout: 5 * time.Second, MaxWait: time.Minute}

func TestReadsRetryAfterAsSecondsOrAsAnHTTPDate(t *testing.T) {
	now := time.Date(2026, 11, 28, 7, 27, 30, 0, time.UTC)
	cases := []struct {
		value string
		want  time.Duration
		ok    bool
	}{
		{" 120 ", 120 * time.Second, true},
		{"Sat, 28 Nov 2026 07:28:00 GMT", 30 * time.Second, true},
		{"Sat, 28 Nov 2026 07:00:00 GMT", 0, true},
		{"-5", 0, true},
		{"soon", 0, false},
		{"", 0, false},
	}
	for _, c := range cases {
		got, ok := httpx.ParseRetryAfter(c.value, now)
		if got != c.want || ok != c.ok {
			t.Errorf("ParseRetryAfter(%q) = %v, %v, want %v, %v", c.value, got, ok, c.want, c.ok)
		}
	}
}

// fakeClient records the waits instead of sleeping.
func fakeClient(jitter func(time.Duration) time.Duration) (*httpx.Client, *[]time.Duration) {
	var mu sync.Mutex
	var waits []time.Duration
	c := httpx.New("test")
	c.Sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
	if jitter != nil {
		c.Jitter = jitter
	}
	return c, &waits
}

// failFirst answers status (with Retry-After when set) to the first n requests, then 200.
func failFirst(t *testing.T, n int32, status int, retryAfter string) (*httptest.Server, *atomic.Int32) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) <= n {
			if retryAfter != "" {
				w.Header().Set("Retry-After", retryAfter)
			}
			http.Error(w, "busy", status)
			return
		}
		w.Write([]byte("ok"))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestCallersToldTheSameRetryAfterRetryAtDifferentTimesAfterIt(t *testing.T) {
	c, waits := fakeClient(nil)
	var wg sync.WaitGroup
	for range 5 {
		srv, _ := failFirst(t, 1, http.StatusTooManyRequests, "5")
		wg.Go(func() {
			if _, err := c.Get(context.Background(), policy, srv.URL, nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	seen := map[time.Duration]bool{}
	for _, w := range *waits {
		if w < 5*time.Second || w >= 6*time.Second {
			t.Errorf("wait %v is not within [5s, 6s)", w)
		}
		seen[w] = true
	}
	if len(*waits) != 5 || len(seen) != 5 {
		t.Errorf("waits = %v, want 5 different ones", *waits)
	}
}

func TestWithoutRetryAfterBacksOffExponentiallyWithJitter(t *testing.T) {
	c, waits := fakeClient(func(n time.Duration) time.Duration { return n / 4 })
	srv, calls := failFirst(t, 2, http.StatusServiceUnavailable, "")

	body, err := c.Get(context.Background(), policy, srv.URL, nil)

	if err != nil || string(body) != "ok" || calls.Load() != 3 {
		t.Fatalf("body %q, err %v, calls %d", body, err, calls.Load())
	}
	want := []time.Duration{750 * time.Millisecond, 1500 * time.Millisecond}
	if len(*waits) != 2 || (*waits)[0] != want[0] || (*waits)[1] != want[1] {
		t.Errorf("waits = %v, want %v (half the base plus jitter, doubling)", *waits, want)
	}
}

func TestGivesUpOnClientErrorsAfterTheLastAttemptAndOnARetryAfterPastTheCap(t *testing.T) {
	cases := []struct {
		status     int
		retryAfter string
		calls      int32
	}{
		{http.StatusUnauthorized, "", 1},
		{http.StatusInternalServerError, "", 3},
		{http.StatusTooManyRequests, "3600", 1},
	}
	for _, tc := range cases {
		c, _ := fakeClient(nil)
		srv, calls := failFirst(t, 100, tc.status, tc.retryAfter)
		_, err := c.Get(context.Background(), policy, srv.URL, nil)
		var status *httpx.StatusError
		if !errors.As(err, &status) || status.Code != tc.status || calls.Load() != tc.calls {
			t.Errorf("status %d: err %v after %d calls, want a StatusError after %d", tc.status, err, calls.Load(), tc.calls)
		}
	}
}

func TestATryThatOutlastsItsDeadlineFailsAndIsRetried(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			<-r.Context().Done()
			return
		}
		w.Write([]byte("ok"))
	}))
	defer srv.Close()
	c, _ := fakeClient(nil)
	quick := policy
	quick.RequestTimeout = 100 * time.Millisecond

	body, err := c.Get(context.Background(), quick, srv.URL, nil)

	if err != nil || string(body) != "ok" || calls.Load() != 2 {
		t.Errorf("body %q, err %v, calls %d; want the second try to succeed", body, err, calls.Load())
	}
}

func TestARequestWithoutASecretFollowsRedirects(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("moved")) }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusMovedPermanently)
	}))
	defer srv.Close()
	c, _ := fakeClient(nil)

	body, err := c.Get(context.Background(), policy, srv.URL, nil)

	if err != nil || string(body) != "moved" {
		t.Errorf("body %q, err %v", body, err)
	}
}

func TestAnErrorWithoutASecretQuotesTheStartOfTheReply(t *testing.T) {
	srv, _ := failFirst(t, 100, http.StatusBadRequest, "")
	c, _ := fakeClient(nil)

	_, err := c.Get(context.Background(), policy, srv.URL, nil)

	if err == nil || err.Error() != "HTTP 400: busy" {
		t.Errorf("err = %v", err)
	}
}

// rawServer answers every connection with reply, byte for byte, and counts the connections.
func rawServer(t *testing.T, reply string) (string, *atomic.Int32) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var conns atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conns.Add(1)
			go func() {
				defer conn.Close()
				http.ReadRequest(bufio.NewReader(conn))
				io.WriteString(conn, reply)
			}()
		}
	}()
	return "http://" + ln.Addr().String(), &conns
}

const key = "pfk-3b9XqT7mLw2ZcV8nRy4KdJ6hGs1FpA0e"

// leaked returns the first 6-character piece of key in text, or "".
func leaked(text string) string {
	for i := 0; i+6 <= len(key); i++ {
		if strings.Contains(text, key[i:i+6]) {
			return key[i : i+6]
		}
	}
	return ""
}

func TestAKeyedRequestsErrorNamesWhatFailedAndNeverQuotesTheReply(t *testing.T) {
	cases := []struct {
		name, reply, want string
		tries             int32
	}{
		{"a malformed redirect", "HTTP/1.1 302 Found\r\nLocation: /%zz" + key[4:24] + "\r\nContent-Length: 0\r\n\r\n", "follows no redirect", 1},
		{"a malformed status line", "HTTP/1.1 2" + key[10:30] + "\r\n\r\n", "malformed", 3},
		{"a malformed header", "HTTP/1.1 200 OK\r\n" + key[6:28] + "\r\n\r\n", "malformed", 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			url, conns := rawServer(t, c.reply)
			client, _ := fakeClient(nil)
			req := httpx.Request{Method: http.MethodPost, URL: url, Header: http.Header{"Authorization": {"Bearer " + key}}, Body: []byte("{}"), Secret: key}

			_, err := client.Do(context.Background(), policy, req)

			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want one saying %q", err, c.want)
			}
			if piece := leaked(err.Error()); piece != "" {
				t.Errorf("err %q holds %q, a piece of the key", err, piece)
			}
			if got := conns.Load(); got != c.tries {
				t.Errorf("tried %d times, want %d", got, c.tries)
			}
		})
	}
}
