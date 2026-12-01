package serve

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func files(t *testing.T, n int) string {
	dir := t.TempDir()
	for i := range n {
		body := fmt.Sprintf("%d %s", i, strings.Repeat("x", 1000))
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.json", i)), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func serveGet(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.String()
}

func TestTheCacheStaysWithinItsBoundAndStillServesEveryFile(t *testing.T) {
	h, err := newHandler(files(t, 10), 4000)
	if err != nil {
		t.Fatal(err)
	}

	for round := range 2 {
		for i := range 10 {
			if code, body := serveGet(t, h, fmt.Sprintf("/%d.json", i)); code != 200 || !strings.HasPrefix(body, fmt.Sprintf("%d ", i)) {
				t.Fatalf("round %d, file %d: %d %q", round, i, code, body[:min(len(body), 20)])
			}
			if h.bytes > h.maxBytes {
				t.Fatalf("cache holds %d bytes, bound %d", h.bytes, h.maxBytes)
			}
		}
	}
	if len(h.cache) == 0 || len(h.cache) >= 10 || h.recent.Len() != len(h.cache) {
		t.Errorf("cache holds %d files, list %d", len(h.cache), h.recent.Len())
	}
}

func TestTheCacheDropsFilesDeletedFromDisk(t *testing.T) {
	dir := files(t, 3)
	h, err := newHandler(dir, maxCacheBytes)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return clock }
	for i := range 3 {
		serveGet(t, h, fmt.Sprintf("/%d.json", i))
	}
	os.Remove(filepath.Join(dir, "0.json"))
	os.Remove(filepath.Join(dir, "1.json"))

	if code, _ := serveGet(t, h, "/0.json"); code != http.StatusNotFound {
		t.Errorf("a deleted file gave %d", code)
	}
	if _, ok := h.cache["0.json"]; ok {
		t.Error("a deleted file that was asked for stayed cached")
	}

	clock = clock.Add(sweepEvery)
	serveGet(t, h, "/2.json")
	if _, ok := h.cache["1.json"]; ok || len(h.cache) != 1 {
		t.Errorf("after a sweep the cache holds %d files, want only 2.json", len(h.cache))
	}
}
