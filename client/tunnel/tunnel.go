// Package tunnel carries the Android app's catalog requests to a Paper Feed server over Tailcat,
// so a reader reaches the server by its pairing code alone: no VPN, account or open port. The
// app binds it with gomobile, so its exported API uses only types gomobile can bind.
//
// The pairing code is a Tailcat address, which holds the server's WireGuard pre-shared key, so it
// is a bearer secret. It never leaves the tunnel's handshake: requests go to a constant host, and
// errors and logs never hold the code, the server's address or a request.
package tunnel

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"

	"github.com/tailscale/tailcat"
	"tailscale.com/types/logger"
)

// The text of every error Open and Get return.
const (
	ErrInvalidCode    = "invalid pairing code"
	ErrNoPresharedKey = "pairing code without a pre-shared key"
	ErrUnreachable    = "unreachable"
	ErrTimeout        = "timeout"
	ErrTooLarge       = "reply too large"
	ErrCanceled       = "canceled"
	ErrFailed         = "failed"
)

// MaxBytes bounds a reply's body, as the app bounds catalog files fetched over the web.
const MaxBytes = 32 << 20

const catalogPort = 8080

// host is the Host of every request. The tunnel ignores it, so no request carries anything that
// tells one server from another.
const host = "paper-feed.invalid"

var quiet sync.Once

// Session reaches the server a pairing code names. Its requests share one Tailcat client and
// one connection pool until Close.
type Session struct {
	client    *tailcat.Client
	http      *http.Client
	transport *http.Transport
	userAgent string
	ctx       context.Context
	cancel    context.CancelFunc
}

// Open checks code and returns a session to its server. The tunnel comes up at the first Get.
func Open(code string, userAgent string) (*Session, error) {
	info, err := tailcat.ParseAddr(tailcat.Addr(code))
	if err != nil || info.ServerDiscoPublic.IsZero() || len(info.Region) == 0 && info.RegionID <= 0 {
		return nil, errors.New(ErrInvalidCode)
	}
	if info.PresharedKey.IsZero() {
		return nil, errors.New(ErrNoPresharedKey)
	}
	// gomobile sends the standard logger to logcat, and Tailcat's dependencies log through it.
	quiet.Do(func() { log.SetOutput(io.Discard) })

	ctx, cancel := context.WithCancel(context.Background())
	s := &Session{
		client:    &tailcat.Client{Server: tailcat.Addr(code), Logf: logger.Discard},
		userAgent: userAgent,
		ctx:       ctx,
		cancel:    cancel,
	}
	s.transport = &http.Transport{
		// net/http dials apart from the request that asked, so a dial can outlive it. The
		// session's context ends any dial still running when the session closes.
		DialContext: func(dial context.Context, _, _ string) (net.Conn, error) {
			dial, stop := withSession(dial, s.ctx)
			defer stop()
			return s.client.DialTCPPort(dial, catalogPort)
		},
		MaxIdleConnsPerHost: 1,
	}
	s.http = &http.Client{
		Transport:     s.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return s, nil
}

// Request is one GET, which Cancel ends from any thread.
type Request struct {
	path   string
	ctx    context.Context
	cancel context.CancelFunc
}

// NewRequest returns a GET of path, such as "/v1/index.json", on the catalog server.
func NewRequest(path string) *Request {
	ctx, cancel := context.WithCancel(context.Background())
	return &Request{path: path, ctx: ctx, cancel: cancel}
}

// Cancel ends the request, whether it has started or not.
func (r *Request) Cancel() { r.cancel() }

// Response is the server's reply. It follows no redirect: a 3xx reply is returned as it is.
type Response struct {
	Status     int
	RetryAfter string
	Location   string
	Body       []byte
}

// Get sends r through the tunnel and reads the whole reply, up to MaxBytes.
func (s *Session) Get(r *Request) (*Response, error) {
	defer r.cancel()
	ctx, stop := withSession(r.ctx, s.ctx)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, (&url.URL{Scheme: "http", Host: host, Path: r.path}).String(), nil)
	if err != nil {
		return nil, errors.New(ErrFailed)
	}
	req.Header.Set("User-Agent", s.userAgent)
	resp, err := s.http.Do(req)
	if err != nil {
		return nil, failure(ctx, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return nil, failure(ctx, err)
	}
	if len(body) > MaxBytes {
		return nil, errors.New(ErrTooLarge)
	}
	return &Response{
		Status:     resp.StatusCode,
		RetryAfter: resp.Header.Get("Retry-After"),
		Location:   resp.Header.Get("Location"),
		Body:       body,
	}, nil
}

// Close ends every request and dial of the session, and shuts its tunnel down in the
// background, so it never blocks the caller.
func (s *Session) Close() {
	s.cancel()
	s.transport.CloseIdleConnections()
	go s.client.Close()
}

func withSession(ctx, session context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(session, cancel)
	return ctx, func() { stop(); cancel() }
}

// failure reduces err to one of the fixed errors, since Tailcat's errors can name the server.
func failure(ctx context.Context, err error) error {
	var netErr net.Error
	var opErr *net.OpError
	var dnsErr *net.DNSError
	switch {
	case ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded):
		return errors.New(ErrCanceled)
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return errors.New(ErrTimeout)
	case errors.As(err, &dnsErr), errors.As(err, &opErr):
		return errors.New(ErrUnreachable)
	}
	return errors.New(ErrFailed)
}
