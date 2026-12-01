package llm_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/llm"
)

const key = "sk-test-0123456789"

func keyFile(t *testing.T) string {
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(key+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

type seen struct {
	path   string
	header http.Header
	body   map[string]any
}

// record serves reply and keeps what the last request carried.
func record(t *testing.T, status int, reply string) (*httptest.Server, *seen) {
	var s seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s = seen{path: r.URL.Path, header: r.Header.Clone()}
		json.Unmarshal(raw, &s.body)
		w.WriteHeader(status)
		io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	return srv, &s
}

func provider(t *testing.T, spec llm.Spec) *llm.Provider {
	t.Helper()
	if err := spec.Normalize(); err != nil {
		t.Fatal(err)
	}
	client := httpx.New("test")
	client.Sleep = func(context.Context, time.Duration) error { return nil }
	return llm.New("test", spec, client)
}

func TestOpenAIProviderSendsAChatCompletionWithTheKeyFromItsFile(t *testing.T) {
	srv, got := record(t, 200, `{"choices": [{"message": {"role": "assistant", "content": "rated"}}]}`)
	p := provider(t, llm.Spec{
		Type: "openai", BaseURL: srv.URL + "/v1/", Model: "morph-dsv41flash", APIKeyFile: keyFile(t),
		MaxTokens: 900, Params: map[string]any{"temperature": 0.2},
	})

	text, err := p.Complete(context.Background(), "rate these", nil)

	if err != nil || text != "rated" {
		t.Fatalf("text %q, err %v", text, err)
	}
	if got.path != "/v1/chat/completions" || got.header.Get("Authorization") != "Bearer "+key {
		t.Errorf("path %q, authorization %q", got.path, got.header.Get("Authorization"))
	}
	msgs, _ := got.body["messages"].([]any)
	if got.body["model"] != "morph-dsv41flash" || got.body["temperature"] != 0.2 || got.body["max_tokens"] != 900.0 || len(msgs) != 1 {
		t.Errorf("body = %v", got.body)
	}
}

func TestOpenAIProviderWithoutAKeyFileSendsNoAuthorization(t *testing.T) {
	srv, got := record(t, 200, `{"choices": [{"message": {"content": "ok"}}]}`)
	p := provider(t, llm.Spec{Type: "openai", BaseURL: srv.URL, Model: "qwen3:8b"})

	if _, err := p.Complete(context.Background(), "hi", nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.header["Authorization"]; ok {
		t.Errorf("sent Authorization %q", got.header.Get("Authorization"))
	}
}

func TestAnthropicProviderSpeaksTheMessagesAPI(t *testing.T) {
	srv, got := record(t, 200, `{"type": "message", "content": [
        {"type": "thinking", "thinking": ""},
        {"type": "text", "text": "{\"papers\": "},
        {"type": "text", "text": "[]}"}
    ], "stop_reason": "end_turn"}`)
	p := provider(t, llm.Spec{Type: "anthropic", BaseURL: srv.URL, Model: "claude-opus-5-5", APIKeyFile: keyFile(t)})

	text, err := p.Complete(context.Background(), "rate these", nil)

	if err != nil || text != `{"papers": []}` {
		t.Fatalf("text %q, err %v", text, err)
	}
	if got.path != "/v1/messages" || got.header.Get("X-Api-Key") != key || got.header.Get("Anthropic-Version") != "2026-10-21" {
		t.Errorf("path %q, headers %v", got.path, got.header)
	}
	if _, ok := got.header["Authorization"]; ok {
		t.Error("sent an Authorization header to Anthropic")
	}
	if got.body["model"] != "claude-opus-5-5" || got.body["max_tokens"] != 16000.0 {
		t.Errorf("body = %v", got.body)
	}
}

func TestAnthropicRefusalIsAnError(t *testing.T) {
	srv, _ := record(t, 200, `{"content": [], "stop_reason": "refusal"}`)
	p := provider(t, llm.Spec{Type: "anthropic", BaseURL: srv.URL, Model: "m", APIKeyFile: keyFile(t)})

	if _, err := p.Complete(context.Background(), "x", nil); err == nil {
		t.Error("a refusal returned no error")
	}
}

// longKey is long enough that an echo of it straddles any cutoff of an error message.
const longKey = "pfk-Q7vZr2XmK9cTnB4wLs8YhE3uDj6GaPf1RoVi5NxWqMz0HbCtUkSyJe7AlOgId2"

// leak returns a run of six characters of key that s holds, or "".
func leak(s, key string) string {
	for i := 0; i+6 <= len(key); i++ {
		if strings.Contains(s, key[i:i+6]) {
			return key[i : i+6]
		}
	}
	return ""
}

func longKeyProvider(t *testing.T, typ string, handler http.HandlerFunc) *llm.Provider {
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	path := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(path, []byte(longKey), 0o600); err != nil {
		t.Fatal(err)
	}
	return provider(t, llm.Spec{Type: typ, BaseURL: srv.URL, Model: "m", APIKeyFile: path})
}

func TestErrorsNeverQuoteAReplyThatEchoesTheKey(t *testing.T) {
	for _, typ := range []string{"openai", "anthropic"} {
		p := longKeyProvider(t, typ, func(w http.ResponseWriter, r *http.Request) {
			sent := r.Header.Get("Authorization") + r.Header.Get("X-Api-Key")
			// The key starts before byte 200 of the reply and ends after it.
			http.Error(w, strings.Repeat("x", 180)+" invalid key: "+sent, http.StatusUnauthorized)
		})

		_, err := p.Complete(context.Background(), "x", nil)

		if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
			t.Fatalf("%s: err = %v, want an HTTP 401", typ, err)
		}
		if part := leak(err.Error(), longKey); part != "" {
			t.Errorf("%s: err %q holds %q from the key", typ, err, part)
		}
	}
}

func TestErrorsNameTheDocumentedErrorTypeOfAReply(t *testing.T) {
	p := longKeyProvider(t, "anthropic", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"type": "error", "error": {"type": "authentication_error", "message": "invalid x-api-key `+r.Header.Get("X-Api-Key")+`"}}`)
	})

	_, err := p.Complete(context.Background(), "x", nil)

	if err == nil || err.Error() != "provider test: HTTP 401: authentication_error" {
		t.Errorf("err = %v", err)
	}
}

func TestAnUnknownStopReasonStaysOutOfTheError(t *testing.T) {
	p := longKeyProvider(t, "anthropic", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"content": [], "stop_reason": "`+r.Header.Get("X-Api-Key")+`"}`)
	})

	_, err := p.Complete(context.Background(), "x", nil)

	if err == nil || leak(err.Error(), longKey) != "" || !strings.Contains(err.Error(), "stop_reason unknown") {
		t.Errorf("err = %v", err)
	}
}

func TestSuccessfulReplyThatEchoesTheKeyIsRejected(t *testing.T) {
	for _, typ := range []string{"openai", "anthropic"} {
		t.Run(typ, func(t *testing.T) {
			p := longKeyProvider(t, typ, func(w http.ResponseWriter, r *http.Request) {
				content := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") + r.Header.Get("X-Api-Key")
				io.WriteString(w, `{"choices":[{"message":{"content":"`+content+`"}}],"content":[{"type":"text","text":"`+content+`"}]}`)
			})

			text, err := p.Complete(context.Background(), "rate these", nil)
			if text != "" || err == nil || err.Error() != "provider test: reply contained its API key" {
				t.Fatal("wanted a redacted error and no completion text")
			}
		})
	}
}

func TestAProviderRunsAtMostMaxConcurrencyRequestsAtOnce(t *testing.T) {
	var inFlight, peak atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := inFlight.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		io.WriteString(w, `{"choices": [{"message": {"content": "ok"}}]}`)
	}))
	defer srv.Close()
	p := provider(t, llm.Spec{Type: "openai", BaseURL: srv.URL, Model: "m", MaxConcurrency: 2})

	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := p.Complete(context.Background(), "x", nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()

	if peak.Load() != 2 {
		t.Errorf("peak concurrency %d, want 2", peak.Load())
	}
}

func TestSpecRejectsWhatCannotWork(t *testing.T) {
	for name, spec := range map[string]llm.Spec{
		"unknown type":          {Type: "gemini", Model: "m"},
		"openai without url":    {Type: "openai", Model: "m"},
		"no model":              {Type: "openai", BaseURL: "http://x"},
		"anthropic without key": {Type: "anthropic", Model: "m"},
		"params set the model":  {Type: "openai", BaseURL: "http://x", Model: "m", Params: map[string]any{"model": "n"}},
	} {
		if err := spec.Normalize(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestAKeyNeverFollowsARedirect(t *testing.T) {
	for _, typ := range []string{"openai", "anthropic"} {
		for _, code := range []int{http.StatusTemporaryRedirect, http.StatusFound} {
			var reached atomic.Int32
			elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reached.Add(1)
				io.WriteString(w, `{"choices": [{"message": {"content": "ok"}}], "content": [{"type": "text", "text": "ok"}]}`)
			}))
			defer elsewhere.Close()
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, elsewhere.URL+r.URL.Path, code)
			}))
			defer redirector.Close()
			p := provider(t, llm.Spec{Type: typ, BaseURL: redirector.URL, Model: "m", APIKeyFile: keyFile(t)})

			_, err := p.Complete(context.Background(), "x", nil)

			if err == nil || reached.Load() != 0 {
				t.Errorf("%s, HTTP %d: err %v, the other origin got %d requests", typ, code, err, reached.Load())
			}
		}
	}
}
