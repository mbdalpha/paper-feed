// Package llm sends prompts to the LLM providers the owner configures and reads ratings from the replies.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/secret"
)

// Spec is one [providers.<name>] table.
type Spec struct {
	Type           string         `toml:"type"`
	BaseURL        string         `toml:"base_url"`
	Model          string         `toml:"model"`
	APIKeyFile     string         `toml:"api_key_file"`
	MaxConcurrency int            `toml:"max_concurrency"`
	Timeout        Duration       `toml:"timeout"`
	MaxTokens      int            `toml:"max_tokens"`
	Params         map[string]any `toml:"params"`
}

// Duration reads a TOML string such as "150s" or "2m".
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	if v <= 0 {
		return fmt.Errorf("duration %q must be positive", b)
	}
	d.Duration = v
	return nil
}

// dialect is how one provider type shapes a request and where its reply holds the text.
type dialect struct {
	baseURL   string
	keyNeeded bool
	maxTokens int
	request   func(s Spec, key, prompt string) (string, http.Header, map[string]any)
	replyText func(body []byte) (string, error)
}

var dialects = map[string]dialect{
	"openai": {
		request: func(s Spec, key, prompt string) (string, http.Header, map[string]any) {
			header := http.Header{"Content-Type": {"application/json"}}
			if key != "" {
				header.Set("Authorization", "Bearer "+key)
			}
			body := map[string]any{"model": s.Model, "messages": []map[string]string{{"role": "user", "content": prompt}}}
			if s.MaxTokens > 0 {
				body["max_tokens"] = s.MaxTokens
			}
			return s.BaseURL + "/chat/completions", header, body
		},
		replyText: openAIText,
	},
	// The Anthropic Messages API, API version 2026-10-21. That version rejects temperature,
	// top_p and top_k, so params must not set them.
	"anthropic": {
		baseURL:   "https://api.anthropic.com",
		keyNeeded: true,
		maxTokens: 16000,
		request: func(s Spec, key, prompt string) (string, http.Header, map[string]any) {
			header := http.Header{
				"Content-Type":      {"application/json"},
				"X-Api-Key":         {key},
				"Anthropic-Version": {"2026-10-21"},
			}
			body := map[string]any{
				"model": s.Model, "max_tokens": s.MaxTokens,
				"messages": []map[string]string{{"role": "user", "content": prompt}},
			}
			return s.BaseURL + "/v1/messages", header, body
		},
		replyText: anthropicText,
	},
}

const (
	defaultConcurrency = 4
	defaultTimeout     = 150 * time.Second
)

// Normalize checks the spec and fills in its defaults.
func (s *Spec) Normalize() error {
	d, ok := dialects[s.Type]
	if !ok {
		return fmt.Errorf("type %q is not one of %s", s.Type, strings.Join(slices.Sorted(maps.Keys(dialects)), ", "))
	}
	if s.BaseURL == "" {
		s.BaseURL = d.baseURL
	}
	s.BaseURL = strings.TrimRight(s.BaseURL, "/")
	switch {
	case s.BaseURL == "":
		return errors.New("base_url is required")
	case s.Model == "":
		return errors.New("model is required")
	case d.keyNeeded && s.APIKeyFile == "":
		return errors.New("api_key_file is required")
	case s.MaxConcurrency < 0 || s.MaxTokens < 0:
		return errors.New("max_concurrency and max_tokens must be positive")
	}
	for _, reserved := range []string{"model", "messages"} {
		if _, ok := s.Params[reserved]; ok {
			return fmt.Errorf("params cannot set %s", reserved)
		}
	}
	if s.MaxConcurrency == 0 {
		s.MaxConcurrency = defaultConcurrency
	}
	if s.Timeout.Duration == 0 {
		s.Timeout.Duration = defaultTimeout
	}
	if s.MaxTokens == 0 {
		s.MaxTokens = d.maxTokens
	}
	return nil
}

// Provider completes one prompt at a time per call, and at most MaxConcurrency calls at once
// across every topic that uses it.
type Provider struct {
	name  string
	spec  Spec
	http  *httpx.Client
	slots chan struct{}

	keyOnce sync.Once
	key     string
	keyErr  error
}

func New(name string, s Spec, client *httpx.Client) *Provider {
	return &Provider{name: name, spec: s, http: client, slots: make(chan struct{}, s.MaxConcurrency)}
}

func (p *Provider) Name() string { return p.name }

// Complete sends prompt as one user message and returns the reply's text. beforeTry, when set,
// runs before each try, retries included; an error from it ends Complete without sending.
func (p *Provider) Complete(ctx context.Context, prompt string, beforeTry func() error) (string, error) {
	p.keyOnce.Do(func() {
		if p.spec.APIKeyFile != "" {
			p.key, p.keyErr = secret.Read(p.spec.APIKeyFile)
		}
	})
	if p.keyErr != nil {
		return "", fmt.Errorf("provider %s: %w", p.name, p.keyErr)
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	d := dialects[p.spec.Type]
	url, header, body := d.request(p.spec, p.key, prompt)
	merged := maps.Clone(p.spec.Params)
	if merged == nil {
		merged = map[string]any{}
	}
	maps.Copy(merged, body)
	data, err := json.Marshal(merged)
	if err != nil {
		return "", err
	}
	policy := httpx.Policy{Attempts: 5, BaseDelay: 4 * time.Second, RequestTimeout: p.spec.Timeout.Duration, MaxWait: time.Minute}
	reply, err := p.http.Do(ctx, policy, httpx.Request{Method: http.MethodPost, URL: url, Header: header, Body: data, Secret: p.key, BeforeTry: beforeTry})
	if err != nil {
		return "", fmt.Errorf("provider %s: %w", p.name, err)
	}
	text, err := d.replyText(reply)
	if err != nil {
		return "", fmt.Errorf("provider %s: %w", p.name, err)
	}
	if containsKey(text, p.key) {
		return "", fmt.Errorf("provider %s: reply contained its API key", p.name)
	}
	return text, nil
}

// Rate completes a rating prompt and checks the decoded ratings before they can be published.
func (p *Provider) Rate(ctx context.Context, prompt string, count int, beforeTry func() error) (map[int]catalog.Rating, error) {
	text, err := p.Complete(ctx, prompt, beforeTry)
	if err != nil {
		return nil, err
	}
	ratings := parseRatings(text, count, p.key)
	if ratings == nil {
		return nil, fmt.Errorf("provider %s: reply contained its API key", p.name)
	}
	return ratings, nil
}

func openAIText(body []byte) (string, error) {
	var reply struct {
		Choices []struct {
			Message struct {
				Content *string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("reading reply: %w", err)
	}
	if len(reply.Choices) == 0 || reply.Choices[0].Message.Content == nil {
		return "", errors.New("reply had no message content")
	}
	return *reply.Choices[0].Message.Content, nil
}

// stopReasons are the stop_reason values the Messages API documents. Any other value is text from
// the server, which stays out of the logs.
var stopReasons = []string{"end_turn", "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal", "model_context_window_exceeded"}

func anthropicText(body []byte) (string, error) {
	var reply struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		return "", fmt.Errorf("reading reply: %w", err)
	}
	if reply.StopReason == "refusal" {
		return "", errors.New("the model declined the request")
	}
	var text strings.Builder
	for _, block := range reply.Content {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	if text.Len() == 0 {
		reason := reply.StopReason
		if !slices.Contains(stopReasons, reason) {
			reason = "unknown"
		}
		return "", fmt.Errorf("reply had no text (stop_reason %s)", reason)
	}
	return text.String(), nil
}
