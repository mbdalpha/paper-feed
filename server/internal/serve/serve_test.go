package serve_test

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/serve"
)

const index = `{"schema": 1, "topics": []}` + "\n"

func server(t *testing.T) (*httptest.Server, string) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "v1", "topics", "ai-safety"), 0o755)
	os.WriteFile(filepath.Join(dir, "v1", "index.json"), []byte(index), 0o644)
	os.WriteFile(filepath.Join(dir, "v1", ".index.json.123.tmp"), []byte("partial"), 0o644)
	os.WriteFile(filepath.Join(filepath.Dir(dir), "secret.txt"), []byte("outside"), 0o644)
	h, err := serve.Handler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, dir
}

func get(t *testing.T, url string, header map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := (&http.Transport{DisableCompression: true}).RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func TestServesJSONWithAStrongETagAndRevalidates(t *testing.T) {
	srv, _ := server(t)
	sum := sha256.Sum256([]byte(index))
	etag := `"` + hex.EncodeToString(sum[:]) + `"`

	resp, body := get(t, srv.URL+"/v1/index.json", nil)

	if resp.StatusCode != 200 || string(body) != index || resp.Header.Get("ETag") != etag ||
		resp.Header.Get("Content-Type") != "application/json; charset=utf-8" || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("status %d, headers %v, body %q", resp.StatusCode, resp.Header, body)
	}
	resp, body = get(t, srv.URL+"/v1/index.json", map[string]string{"If-None-Match": etag})
	if resp.StatusCode != http.StatusNotModified || len(body) != 0 {
		t.Errorf("revalidation: status %d, body %q", resp.StatusCode, body)
	}
}

func TestGzipsForClientsThatAskAndStillRevalidates(t *testing.T) {
	srv, _ := server(t)

	resp, body := get(t, srv.URL+"/v1/index.json", map[string]string{"Accept-Encoding": "br, gzip;q=0.8"})

	if resp.Header.Get("Content-Encoding") != "gzip" || resp.Header.Get("Vary") != "Accept-Encoding" {
		t.Fatalf("headers %v", resp.Header)
	}
	zr, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	plain, _ := io.ReadAll(zr)
	if string(plain) != index {
		t.Errorf("gunzipped %q", plain)
	}
	resp, _ = get(t, srv.URL+"/v1/index.json", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": resp.Header.Get("ETag")})
	if resp.StatusCode != http.StatusNotModified {
		t.Errorf("revalidating the gzip ETag gave %d", resp.StatusCode)
	}
	resp, _ = get(t, srv.URL+"/v1/index.json", map[string]string{"Accept-Encoding": "gzip;q=0"})
	if resp.Header.Get("Content-Encoding") != "" {
		t.Errorf("gzipped for a client that refused it")
	}
}

func TestServesTheNewBytesAfterAFileIsReplaced(t *testing.T) {
	srv, dir := server(t)
	get(t, srv.URL+"/v1/index.json", nil)
	path := filepath.Join(dir, "v1", "index.json")
	os.WriteFile(path, []byte(`{"schema": 1, "topics": [], "name": "new"}`), 0o644)
	os.Chtimes(path, time.Now().Add(time.Minute), time.Now().Add(time.Minute))

	_, body := get(t, srv.URL+"/v1/index.json", nil)

	if !bytes.Contains(body, []byte("new")) {
		t.Errorf("served stale bytes %q", body)
	}
}

func TestHidesDirectoriesTempFilesAndPathsOutsideTheCatalog(t *testing.T) {
	srv, _ := server(t)
	for _, path := range []string{"/", "/v1/", "/v1/topics/ai-safety", "/v1/.index.json.123.tmp", "/v1/missing.json", "/../secret.txt", "/v1/%2e%2e/%2e%2e/secret.txt"} {
		if resp, body := get(t, srv.URL+path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d %q, want 404", path, resp.StatusCode, body)
		}
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/v1/index.json", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST = %d", resp.StatusCode)
	}
}

func TestServesTheGenerationV1LinksToAndHidesTheOthers(t *testing.T) {
	dir := t.TempDir()
	stamp := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)
	for _, gen := range []string{"1", "2"} {
		path := filepath.Join(dir, ".generations", gen, "v1", "index.json")
		os.MkdirAll(filepath.Dir(path), 0o755)
		os.WriteFile(path, []byte(`{"generation": `+gen+`}`), 0o644)
		// The same size and time, so only the file itself tells the two apart.
		os.Chtimes(path, stamp, stamp)
	}
	os.Symlink(".generations/1/v1", filepath.Join(dir, "v1"))
	h, err := serve.Handler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	if _, body := get(t, srv.URL+"/v1/index.json", nil); string(body) != `{"generation": 1}` {
		t.Fatalf("served %q before the switch", body)
	}

	os.Symlink(".generations/2/v1", filepath.Join(dir, ".v1.tmp"))
	if err := os.Rename(filepath.Join(dir, ".v1.tmp"), filepath.Join(dir, "v1")); err != nil {
		t.Fatal(err)
	}

	if _, body := get(t, srv.URL+"/v1/index.json", nil); string(body) != `{"generation": 2}` {
		t.Errorf("served %q after the switch, want generation 2", body)
	}
	for _, path := range []string{"/.generations/1/v1/index.json", "/.generations/2/v1/index.json", "/.v1.tmp/index.json"} {
		if resp, _ := get(t, srv.URL+path, nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s = %d, want 404", path, resp.StatusCode)
		}
	}
}
