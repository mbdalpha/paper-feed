package tunnel

import (
	"context"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tailscale/tailcat"
	"tailscale.com/envknob"
	"tailscale.com/net/netcheck"
	"tailscale.com/syncs"
	"tailscale.com/tailcfg"
	"tailscale.com/tstest/integration"
	"tailscale.com/types/logger"
)

// TestMain skips the probes of the outside network that netcheck would otherwise wait on, as
// Tailcat's own tests do, so every tunnel here runs over a relay on localhost alone.
func TestMain(m *testing.M) {
	envknob.Setenv("IN_TS_TEST", "true")
	netcheck.HookStartCaptivePortalDetection.SetForTest(func(context.Context, *netcheck.Client, *tailcfg.DERPMap, tailcfg.DERPRegionID, func(bool)) (<-chan struct{}, func()) {
		return syncs.ClosedChan(), func() {}
	})
	os.Exit(m.Run())
}

var fixedErrors = []string{ErrInvalidCode, ErrNoPresharedKey, ErrUnreachable, ErrTimeout, ErrTooLarge, ErrCanceled, ErrFailed}

func serve(t *testing.T, handler http.Handler) string {
	t.Helper()
	dm := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	s := &tailcat.Server{Logf: logger.Discard, Region: dm.Regions[1]}
	t.Cleanup(func() { s.Close() })
	ln, err := s.Listen(context.Background(), "tcp", ":8080")
	if err != nil {
		t.Fatal(err)
	}
	go http.Serve(ln, handler)
	return string(s.TailcatAddr())
}

func open(t *testing.T, code string) *Session {
	t.Helper()
	s, err := Open(code, "PaperFeed/test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func get(t *testing.T, s *Session, path string) (*Response, error) {
	t.Helper()
	resp, err := s.Get(NewRequest(path))
	if err != nil && !slices.Contains(fixedErrors, err.Error()) {
		t.Fatalf("Get(%q) = %q, not one of the fixed errors", path, err)
	}
	return resp, err
}

func TestGetsCatalogFilesThroughTheTunnelWithoutTheCode(t *testing.T) {
	t.Parallel()
	index := `{"schema": 1, "topics": []}`
	requests := make(chan *http.Request, 4)
	code := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r
		if r.URL.Path != "/v1/index.json" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, index)
	}))
	s := open(t, code)

	for range 2 {
		resp, err := get(t, s, "/v1/index.json")
		if err != nil {
			t.Fatal(err)
		}
		if resp.Status != 200 || string(resp.Body) != index {
			t.Fatalf("got %d %q, want 200 %q", resp.Status, resp.Body, index)
		}
		r := <-requests
		if r.Method != http.MethodGet || r.Host != "paper-feed.invalid" || r.UserAgent() != "PaperFeed/test" {
			t.Errorf("server got %s %s from %q, want GET paper-feed.invalid from PaperFeed/test", r.Method, r.Host, r.UserAgent())
		}
		for name, values := range r.Header {
			for _, value := range values {
				if strings.Contains(value, code[2:18]) {
					t.Errorf("header %s holds the pairing code", name)
				}
			}
		}
	}
}

func TestReturnsStatusRetryAfterAndRedirectsWithoutFollowing(t *testing.T) {
	t.Parallel()
	followed := make(chan struct{}, 1)
	code := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/busy":
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "try later")
		case "/moved":
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		default:
			followed <- struct{}{}
		}
	}))
	s := open(t, code)

	busy, err := get(t, s, "/busy")
	if err != nil {
		t.Fatal(err)
	}
	if busy.Status != 503 || busy.RetryAfter != "7" || string(busy.Body) != "try later" {
		t.Errorf("got %d, Retry-After %q, %q; want 503, 7, try later", busy.Status, busy.RetryAfter, busy.Body)
	}
	moved, err := get(t, s, "/moved")
	if err != nil {
		t.Fatal(err)
	}
	if moved.Status != 302 || moved.Location != "/elsewhere" {
		t.Errorf("got %d to %q, want 302 to /elsewhere", moved.Status, moved.Location)
	}
	select {
	case <-followed:
		t.Error("the redirect was followed")
	default:
	}
}

func TestReadsUpToMaxBytes(t *testing.T) {
	t.Parallel()
	code := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		size := MaxBytes
		if r.URL.Path == "/over" {
			size++
		}
		w.Write(make([]byte, size))
	}))
	s := open(t, code)

	if resp, err := get(t, s, "/limit"); err != nil || len(resp.Body) != MaxBytes {
		t.Errorf("a reply of MaxBytes: %v", err)
	}
	if _, err := get(t, s, "/over"); err == nil || err.Error() != ErrTooLarge {
		t.Errorf("a reply over MaxBytes: got %v, want %q", err, ErrTooLarge)
	}
}

func TestCancelAndCloseEndARequestTheServerNeverAnswers(t *testing.T) {
	t.Parallel()
	started := make(chan struct{}, 2)
	code := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-r.Context().Done()
	}))
	s := open(t, code)

	for name, end := range map[string]func(*Request){
		"Cancel": (*Request).Cancel,
		"Close":  func(*Request) { s.Close() },
	} {
		r := NewRequest("/v1/index.json")
		done := make(chan error, 1)
		go func() {
			_, err := s.Get(r)
			done <- err
		}()
		<-started
		end(r)
		select {
		case err := <-done:
			if err == nil || err.Error() != ErrCanceled {
				t.Errorf("after %s: got %v, want %q", name, err, ErrCanceled)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("Get did not return after %s", name)
		}
	}
	if _, err := get(t, s, "/v1/index.json"); err == nil {
		t.Error("a closed session still sends requests")
	}
}

func TestAServerThatIsGoneTimesOut(t *testing.T) {
	t.Parallel()
	dm := integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1")
	gone := &tailcat.Server{Logf: logger.Discard, Region: dm.Regions[1]}
	if err := gone.Start(); err != nil {
		t.Fatal(err)
	}
	code := string(gone.TailcatAddr())
	gone.Close()
	s := open(t, code)

	if _, err := get(t, s, "/v1/index.json"); err == nil || err.Error() != ErrTimeout {
		t.Errorf("got %v, want %q", err, ErrTimeout)
	}
}

func TestOpenAcceptsOnlyAWholeCodeWithAPresharedKey(t *testing.T) {
	t.Parallel()
	info := tailcat.NewPrivateKey().Public
	info.RegionID = 1
	code := string(info.Addr())
	if _, err := Open(code, ""); err != nil {
		t.Fatalf("Open(a server's code) = %v", err)
	}
	noKey := info
	noKey.PresharedKey = tailcat.PresharedKey{}
	for name, tc := range map[string]struct{ code, want string }{
		"empty":                 {"", ErrInvalidCode},
		"web address":           {"https://papers.example.org/", ErrInvalidCode},
		"lower case":            {strings.ToLower(code), ErrInvalidCode},
		"cut short":             {code[:len(code)-8], ErrInvalidCode},
		"no pre-shared key":     {string(noKey.Addr()), ErrNoPresharedKey},
		"with a trailing space": {code + " ", ErrInvalidCode},
	} {
		_, err := Open(tc.code, "")
		if err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
