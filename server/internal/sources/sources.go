// Package sources fetches candidate papers from arXiv, bioRxiv, medRxiv, OpenAlex and Hugging Face.
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
)

// Spec is one [[topics.sources]] entry. Each type reads only some of the fields; see kinds.
type Spec struct {
	Type         string   `toml:"type"`
	BaseURL      string   `toml:"base_url"`
	Categories   []string `toml:"categories"`
	Query        string   `toml:"query"`
	LookbackDays int      `toml:"lookback_days"`
	Search       string   `toml:"search"`
	Filter       string   `toml:"filter"`
	OpenAccess   *bool    `toml:"open_access"`
	Mailto       string   `toml:"mailto"`
	APIKeyFile   string   `toml:"api_key_file"`
}

type fetchFunc func(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error)

type kind struct {
	baseURL string
	// fields are the optional fields the type reads besides type and base_url.
	fields []string
	// required returns what the spec lacks, or "".
	required func(s Spec) string
	fetch    fetchFunc
}

var kinds = map[string]kind{
	"arxiv": {
		baseURL:  "https://export.arxiv.org/api",
		fields:   []string{"categories", "query", "lookback_days"},
		required: func(s Spec) string { return when(len(s.Categories) == 0 && s.Query == "", "categories or query") },
		fetch:    fetchArxiv,
	},
	"biorxiv": {
		baseURL: "https://api.biorxiv.org",
		fields:  []string{"categories", "lookback_days"},
		fetch:   fetchRxiv("biorxiv"),
	},
	"medrxiv": {
		baseURL: "https://api.biorxiv.org",
		fields:  []string{"categories", "lookback_days"},
		fetch:   fetchRxiv("medrxiv"),
	},
	"openalex": {
		baseURL:  "https://api.openalex.org",
		fields:   []string{"search", "filter", "open_access", "mailto", "api_key_file", "lookback_days"},
		required: func(s Spec) string { return when(s.Search == "" && s.Filter == "", "search or filter") },
		fetch:    fetchOpenAlex,
	},
	"huggingface-daily": {
		baseURL: "https://huggingface.co/api",
		fetch:   fetchHuggingFace,
	},
}

func when(missing bool, what string) string {
	if missing {
		return what
	}
	return ""
}

const defaultLookbackDays = 5

// Normalize checks the spec and fills in its defaults.
func (s *Spec) Normalize() error {
	k, ok := kinds[s.Type]
	if !ok {
		names := make([]string, 0, len(kinds))
		for name := range kinds {
			names = append(names, name)
		}
		slices.Sort(names)
		return fmt.Errorf("type %q is not one of %s", s.Type, strings.Join(names, ", "))
	}
	for field, set := range map[string]bool{
		"categories": len(s.Categories) > 0, "query": s.Query != "", "lookback_days": s.LookbackDays != 0,
		"search": s.Search != "", "filter": s.Filter != "", "open_access": s.OpenAccess != nil,
		"mailto": s.Mailto != "", "api_key_file": s.APIKeyFile != "",
	} {
		if set && !slices.Contains(k.fields, field) {
			return fmt.Errorf("%s sources take no %s", s.Type, field)
		}
	}
	if k.required != nil {
		if missing := k.required(*s); missing != "" {
			return fmt.Errorf("%s sources need %s", s.Type, missing)
		}
	}
	if s.LookbackDays < 0 {
		return fmt.Errorf("lookback_days must be positive")
	}
	if s.LookbackDays == 0 && slices.Contains(k.fields, "lookback_days") {
		s.LookbackDays = defaultLookbackDays
	}
	if s.BaseURL == "" {
		s.BaseURL = k.baseURL
	}
	s.BaseURL = strings.TrimRight(s.BaseURL, "/")
	return nil
}

// Pacing is the least time between two requests to one service, across every topic and retry.
// arXiv's gap is fixed at the 3 seconds it asks for.
type Pacing struct {
	OpenAlex time.Duration
	// Rxiv paces api.biorxiv.org, which serves both bioRxiv and medRxiv.
	Rxiv time.Duration
}

// DefaultPacing keeps OpenAlex within the strictest limit it publishes, one request a second for
// heavy queries. api.biorxiv.org publishes no limit.
var DefaultPacing = Pacing{OpenAlex: time.Second, Rxiv: time.Second}

// Env is what every fetch in one refresh shares.
type Env struct {
	HTTP *httpx.Client
	// Today is the UTC date of the refresh, at midnight.
	Today                 time.Time
	Log                   *slog.Logger
	pacing                Pacing
	arxiv, openalex, rxiv gate
}

func NewEnv(client *httpx.Client, today time.Time, log *slog.Logger, pacing Pacing) *Env {
	return &Env{HTTP: client, Today: today, Log: log, pacing: pacing}
}

// Fetch returns the spec's candidates, cleaned to the contract's rules for a paper. A candidate
// that cannot be is left out and logged by id alone. When a later page fails it returns the
// earlier pages along with the error.
func Fetch(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error) {
	got, err := kinds[s.Type].fetch(ctx, env, s)
	var out []catalog.Candidate
	for _, c := range got {
		if c, bad := c.Clean(); bad != nil {
			env.Log.Warn("leaving out a paper whose fields break the contract", "paper", c.ID)
		} else {
			out = append(out, c)
		}
	}
	return out, err
}

// gate spaces requests to one service, however many topics ask it.
type gate struct {
	mu   sync.Mutex
	last time.Time
}

// get fetches url with each try, retries included, at least gap after the last request g let
// through.
func (env *Env) get(ctx context.Context, g *gate, gap time.Duration, p httpx.Policy, req httpx.Request) ([]byte, error) {
	req.Method = http.MethodGet
	req.BeforeTry = func() error { return g.wait(ctx, env.HTTP, gap) }
	return env.HTTP.Do(ctx, p, req)
}

func (g *gate) wait(ctx context.Context, c *httpx.Client, gap time.Duration) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.last.IsZero() {
		if d := g.last.Add(gap).Sub(c.Now()); d > 0 {
			if err := c.Sleep(ctx, d); err != nil {
				return err
			}
		}
	}
	g.last = c.Now()
	return nil
}

var (
	markup = regexp.MustCompile(`</?([a-zA-Z][a-zA-Z0-9:]*)[^<>]*>`)
	blocks = map[string]bool{"p": true, "br": true, "div": true, "li": true, "jats:p": true, "jats:sec": true, "jats:title": true}
)

// plain turns a title or abstract that may hold HTML or JATS markup into collapsed plain text.
// Block tags become spaces and inline tags such as <i> or <sup> vanish.
func plain(s string) string {
	s = markup.ReplaceAllStringFunc(s, func(tag string) string {
		if blocks[strings.ToLower(markup.FindStringSubmatch(tag)[1])] {
			return " "
		}
		return ""
	})
	return catalog.Collapse(html.UnescapeString(s))
}

func day(t time.Time) string { return t.Format(time.DateOnly) }

func ptr(s string) *string { return &s }

// flexInt reads a JSON number that some APIs send as a string.
type flexInt int

func (n *flexInt) UnmarshalJSON(b []byte) error {
	var v json.Number
	if err := json.Unmarshal(b, &v); err != nil {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		v = json.Number(s)
	}
	i, err := strconv.Atoi(string(v))
	*n = flexInt(i)
	return err
}
