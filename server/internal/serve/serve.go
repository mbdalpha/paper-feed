// Package serve publishes the catalog directory over HTTP with ETags and gzip. It keeps no
// per-request data: nothing about a request is logged or stored.
package serve

import (
	"bytes"
	"compress/gzip"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxCacheBytes bounds the files kept in memory, plain and gzipped together.
	maxCacheBytes = 64 << 20
	// sweepEvery is how often the cache drops the files that are gone from disk.
	sweepEvery = time.Minute
)

type handler struct {
	root *os.Root
	now  func() time.Time

	mu       sync.Mutex
	cache    map[string]*list.Element // of *file, most recently served first in recent
	recent   *list.List
	bytes    int
	maxBytes int
	swept    time.Time
}

// file is one file's bytes as served, with and without gzip, valid while the name opens the same
// file with the same size and mtime. A catalog switch opens another file under the same name.
type file struct {
	name    string
	info    fs.FileInfo
	etag    string
	plain   []byte
	gzipped []byte
}

func (f *file) cost() int { return len(f.plain) + len(f.gzipped) }

// Handler serves the files under dir. Paths that leave dir, hidden files and directories are 404s.
func Handler(dir string) (http.Handler, error) {
	return newHandler(dir, maxCacheBytes)
}

func newHandler(dir string, maxBytes int) (*handler, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &handler{root: root, now: time.Now, cache: map[string]*list.Element{}, recent: list.New(), maxBytes: maxBytes}, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if name == "" || strings.HasPrefix(name, ".") || strings.Contains(name, "/.") {
		http.NotFound(w, r)
		return
	}
	f, err := h.load(name)
	if errors.Is(err, fs.ErrNotExist) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "cannot read file", http.StatusInternalServerError)
		return
	}

	header := w.Header()
	contentType := mime.TypeByExtension(path.Ext(name))
	if path.Ext(name) == ".json" {
		contentType = "application/json; charset=utf-8"
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	header.Set("Content-Type", contentType)
	header.Set("Cache-Control", "no-cache")
	header.Set("Vary", "Accept-Encoding")
	body, etag := f.plain, `"`+f.etag+`"`
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		body, etag = f.gzipped, `"`+f.etag+`-gzip"`
		header.Set("Content-Encoding", "gzip")
	}
	header.Set("ETag", etag)
	if matches(r.Header.Get("If-None-Match"), f.etag) {
		header.Del("Content-Encoding")
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	if r.Method == http.MethodHead {
		return
	}
	w.Write(body)
}

func (h *handler) load(name string) (*file, error) {
	h.sweep()
	fh, err := h.root.Open(name)
	if err != nil {
		h.forget(name)
		return nil, err
	}
	defer fh.Close()
	info, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fs.ErrNotExist
	}
	if cached := h.cached(name); cached != nil && os.SameFile(cached.info, info) && cached.info.Size() == info.Size() && cached.info.ModTime().Equal(info.ModTime()) {
		return cached, nil
	}
	plain, err := io.ReadAll(fh)
	if err != nil {
		return nil, err
	}
	var gz bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	zw.Write(plain)
	zw.Close()
	sum := sha256.Sum256(plain)
	f := &file{name: name, info: info, etag: hex.EncodeToString(sum[:]), plain: plain, gzipped: gz.Bytes()}
	h.keep(f)
	return f, nil
}

func (h *handler) cached(name string) *file {
	h.mu.Lock()
	defer h.mu.Unlock()
	e := h.cache[name]
	if e == nil {
		return nil
	}
	h.recent.MoveToFront(e)
	return e.Value.(*file)
}

// keep caches f, evicting the least recently served files to stay within maxBytes.
func (h *handler) keep(f *file) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(f.name)
	if f.cost() > h.maxBytes {
		return
	}
	h.cache[f.name] = h.recent.PushFront(f)
	h.bytes += f.cost()
	for h.bytes > h.maxBytes {
		h.drop(h.recent.Back().Value.(*file).name)
	}
}

func (h *handler) forget(name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(name)
}

// drop removes name from the cache. h.mu must be held.
func (h *handler) drop(name string) {
	if e := h.cache[name]; e != nil {
		h.bytes -= e.Value.(*file).cost()
		h.recent.Remove(e)
		delete(h.cache, name)
	}
}

// sweep drops the cached files that are gone from disk, at most once every sweepEvery.
func (h *handler) sweep() {
	h.mu.Lock()
	if h.now().Sub(h.swept) < sweepEvery {
		h.mu.Unlock()
		return
	}
	h.swept = h.now()
	names := make([]string, 0, len(h.cache))
	for name := range h.cache {
		names = append(names, name)
	}
	h.mu.Unlock()
	for _, name := range names {
		if _, err := h.root.Stat(name); errors.Is(err, fs.ErrNotExist) {
			h.forget(name)
		}
	}
}

// matches reports whether an If-None-Match header names either representation of the file.
func matches(ifNoneMatch, etag string) bool {
	for _, tag := range strings.Split(ifNoneMatch, ",") {
		tag = strings.TrimPrefix(strings.TrimSpace(tag), "W/")
		if tag == "*" || tag == `"`+etag+`"` || tag == `"`+etag+`-gzip"` {
			return true
		}
	}
	return false
}

func acceptsGzip(acceptEncoding string) bool {
	for _, part := range strings.Split(acceptEncoding, ",") {
		name, params, _ := strings.Cut(part, ";")
		name = strings.ToLower(strings.TrimSpace(name))
		if name != "gzip" && name != "*" {
			continue
		}
		q := strings.TrimSpace(params)
		if v, ok := strings.CutPrefix(q, "q="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f == 0 {
				continue
			}
		}
		return true
	}
	return false
}

// Run serves dir on addr until ctx ends. The server's error log is discarded, because even its
// connection errors name client addresses.
func Run(ctx context.Context, addr, dir string, ready func(net.Addr)) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return RunOn(ctx, ln, dir, ready)
}

// RunOn serves dir on ln until ctx ends. It owns and closes ln.
func RunOn(ctx context.Context, ln net.Listener, dir string, ready func(net.Addr)) error {
	defer ln.Close()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	h, err := newHandler(dir, maxCacheBytes)
	if err != nil {
		return err
	}
	defer h.root.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      time.Minute,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
	}()
	if ready != nil {
		ready(ln.Addr())
	}
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-stopped
	return nil
}
