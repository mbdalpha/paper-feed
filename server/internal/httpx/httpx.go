// Package httpx sends HTTP requests with per-try deadlines and retries that honor Retry-After.
package httpx

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const maxBody = 32 << 20

// StatusError is a reply outside 2xx. RetryAfter is set when the server sent a Retry-After header.
// Detail is the start of the reply's body, except for a request that carries a key: a reply can
// echo the key, so Detail then holds only the error codes the reply names from knownCodes.
type StatusError struct {
	Code       int
	RetryAfter *time.Duration
	Detail     string
}

func (e *StatusError) Error() string {
	if e.Detail == "" {
		return fmt.Sprintf("HTTP %d", e.Code)
	}
	return fmt.Sprintf("HTTP %d: %s", e.Code, e.Detail)
}

// knownCodes are the error types and codes the LLM APIs and OpenAlex document. They name the
// problem without quoting the request.
var knownCodes = []string{
	"api_error", "authentication_error", "billing_error", "context_length_exceeded", "daily_budget",
	"insufficient_quota", "invalid_api_key", "invalid_request_error", "model_not_found",
	"not_found_error", "overloaded_error", "permission_error", "rate_limit_error",
	"rate_limit_exceeded", "request_too_large", "server_error", "timeout_error",
	"unsupported_parameter", "unsupported_value",
}

// errorCodes returns the known codes in an error reply such as {"error": {"type": ..., "code": ...}}
// or {"reason": ...}.
func errorCodes(body []byte) string {
	var reply struct {
		Error struct {
			Type any `json:"type"`
			Code any `json:"code"`
		} `json:"error"`
		Reason any `json:"reason"`
	}
	json.Unmarshal(body, &reply)
	var codes []string
	for _, v := range []any{reply.Error.Type, reply.Error.Code, reply.Reason} {
		if code, ok := v.(string); ok && slices.Contains(knownCodes, code) && !slices.Contains(codes, code) {
			codes = append(codes, code)
		}
	}
	return strings.Join(codes, ", ")
}

// snippet is the start of a reply's body, for an error message.
func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200]
	}
	return s
}

// Transient reports whether a later try can succeed.
func (e *StatusError) Transient() bool {
	return e.Code == http.StatusRequestTimeout || e.Code == http.StatusTooManyRequests || e.Code >= 500
}

// transportError is a failure to get any reply: a refused connection, a reset, or a try past its deadline.
type transportError struct{ err error }

func (e *transportError) Error() string { return e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// failed wraps err, a failure to get a reply, so it is retried. For a request that carries a key,
// it keeps only what kind of failure it was: Go's errors can quote the reply, which can echo the key.
func failed(req Request, err error) error {
	if req.Secret == "" {
		return &transportError{err}
	}
	var netErr net.Error
	var cert *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	kind := "the request failed"
	switch {
	case errors.Is(err, context.Canceled):
		kind = "the request was canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		kind = "the request timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		kind = "the connection was refused"
	case errors.As(err, &cert), errors.As(err, &record), errors.As(err, &alert):
		kind = "the TLS handshake failed"
	case strings.Contains(err.Error(), "malformed"):
		kind = "the reply was malformed"
	}
	return &transportError{errors.New(kind)}
}

// Policy says how often to try a request, how long to wait between tries, and how long one try may
// take in all. A Retry-After longer than MaxWait fails at once instead of blocking the run.
type Policy struct {
	Attempts       int
	BaseDelay      time.Duration
	RequestTimeout time.Duration
	MaxWait        time.Duration
}

type Request struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
	// Secret is the key the request carries in Header, if any. A request with a secret follows no
	// redirect, since the key would go to wherever the redirect points, and its errors never quote
	// the reply or Go's own error text.
	Secret string
	// BeforeTry runs before each try, retries included, such as to space requests to one service.
	// An error from it ends Do.
	BeforeTry func() error
}

// Client is safe for concurrent use. Sleep, Jitter and Now are replaced in tests.
type Client struct {
	HTTP      *http.Client
	UserAgent string
	Sleep     func(ctx context.Context, d time.Duration) error
	// Jitter returns a random duration in [0, n).
	Jitter func(n time.Duration) time.Duration
	Now    func() time.Time
}

func New(userAgent string) *Client {
	return &Client{
		HTTP:      &http.Client{},
		UserAgent: userAgent,
		Sleep:     sleep,
		Jitter: func(n time.Duration) time.Duration {
			if n <= 0 {
				return 0
			}
			return rand.N(n)
		},
		Now: time.Now,
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) Get(ctx context.Context, p Policy, url string, header http.Header) ([]byte, error) {
	return c.Do(ctx, p, Request{Method: http.MethodGet, URL: url, Header: header})
}

// Do sends req until it succeeds, fails for good, or runs out of tries. Each wait is the server's
// Retry-After or an exponential backoff, plus random jitter so concurrent callers spread out.
func (c *Client) Do(ctx context.Context, p Policy, req Request) ([]byte, error) {
	for attempt := 1; ; attempt++ {
		if req.BeforeTry != nil {
			if err := req.BeforeTry(); err != nil {
				return nil, err
			}
		}
		body, err := c.once(ctx, p.RequestTimeout, req)
		if err == nil {
			return body, nil
		}
		wait, retry := c.backoff(ctx, err, attempt, p)
		if !retry {
			return nil, err
		}
		if err := c.Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *Client) backoff(ctx context.Context, err error, attempt int, p Policy) (time.Duration, bool) {
	if attempt >= p.Attempts || ctx.Err() != nil {
		return 0, false
	}
	var status *StatusError
	switch {
	case errors.As(err, &status):
		if !status.Transient() {
			return 0, false
		}
		if status.RetryAfter != nil {
			if *status.RetryAfter > p.MaxWait {
				return 0, false
			}
			return *status.RetryAfter + c.Jitter(p.BaseDelay), true
		}
	case !errors.As(err, new(*transportError)):
		return 0, false
	}
	base := p.BaseDelay << (attempt - 1)
	return base/2 + c.Jitter(base), true
}

func (c *Client) once(ctx context.Context, timeout time.Duration, req Request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	r, err := http.NewRequestWithContext(ctx, req.Method, req.URL, body)
	if err != nil {
		return nil, err
	}
	for name, values := range req.Header {
		r.Header[name] = values
	}
	r.Header.Set("User-Agent", c.UserAgent)
	var resp *http.Response
	if req.Secret == "" {
		resp, err = c.HTTP.Do(r)
	} else {
		// The transport alone follows no redirect and never parses a Location header.
		transport := c.HTTP.Transport
		if transport == nil {
			transport = http.DefaultTransport
		}
		resp, err = transport.RoundTrip(r)
	}
	if err != nil {
		return nil, failed(req, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, failed(req, err)
	}
	if len(data) > maxBody {
		return nil, fmt.Errorf("reply is larger than %d MiB", maxBody>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		e := &StatusError{Code: resp.StatusCode, Detail: snippet(data)}
		switch {
		case req.Secret == "":
		case resp.StatusCode >= 300 && resp.StatusCode <= 399:
			e.Detail = "a request that carries a key follows no redirect"
		default:
			e.Detail = errorCodes(data)
		}
		if d, ok := ParseRetryAfter(resp.Header.Get("Retry-After"), c.Now()); ok {
			e.RetryAfter = &d
		}
		return nil, e
	}
	return data, nil
}

// ParseRetryAfter reads a Retry-After header, either delay-seconds or an HTTP date, as a wait from now.
func ParseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), 1<<30)) * time.Second, true
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	return max(at.Sub(now), 0), true
}
