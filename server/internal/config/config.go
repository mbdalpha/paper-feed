// Package config reads and checks the server's TOML config file.
package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/llm"
	"github.com/mbdalpha/paper-feed/server/internal/sources"
)

type Config struct {
	DefaultProvider string              `toml:"default_provider"`
	Server          Server              `toml:"server"`
	Pacing          Pacing              `toml:"pacing"`
	Providers       map[string]llm.Spec `toml:"providers"`
	Topics          []Topic             `toml:"topics"`
}

// Pacing is the [pacing] table: the least time between two requests to a source's API.
type Pacing struct {
	OpenAlex llm.Duration `toml:"openalex"`
	// BioRxiv paces api.biorxiv.org, which serves both biorxiv and medrxiv sources.
	BioRxiv llm.Duration `toml:"biorxiv"`
}

func (p Pacing) Sources() sources.Pacing {
	return sources.Pacing{OpenAlex: p.OpenAlex.Duration, Rxiv: p.BioRxiv.Duration}
}

type Server struct {
	Name          string `toml:"name"`
	StateDir      string `toml:"state_dir"`
	PublicDir     string `toml:"public_dir"`
	Listen        string `toml:"listen"`
	RetentionDays int    `toml:"retention_days"`
}

type Screening string

const (
	ScreenKeywords Screening = "keywords"
	ScreenLLM      Screening = "llm"
	ScreenNone     Screening = "none"
)

type Topic struct {
	ID          string `toml:"id"`
	Name        string `toml:"name"`
	Description string `toml:"description"`
	MaxPerDay   int    `toml:"max_per_day"`
	// MaxLLMRequests caps the topic's LLM requests per UTC day, every retry included.
	MaxLLMRequests int            `toml:"max_llm_requests_per_day"`
	Provider       string         `toml:"provider"`
	Keywords       []string       `toml:"keywords"`
	Screening      Screening      `toml:"screening"`
	Sources        []sources.Spec `toml:"sources"`
}

const (
	defaultName      = "Paper Feed"
	defaultListen    = "127.0.0.1:8080"
	defaultRetention = 30
	defaultMaxPerDay = 60
	// defaultMaxLLMRequests covers a normal day, about 8 requests for 60 papers, five times over
	// for retries and reruns.
	defaultMaxLLMRequests = 50
)

// Load reads the config at path, rejects unknown keys and invalid values, and fills in defaults.
// It reads no key file, so it works where the secrets are absent, such as in a Nix build.
func Load(path string) (*Config, error) {
	var c Config
	meta, err := toml.DecodeFile(path, &c)
	if err != nil {
		return nil, err
	}
	var unknown []string
	for _, k := range meta.Undecoded() {
		// A provider's params go into the request body as they are, so any key under them is
		// known. The decoder reports the keys of a table nested in them as undecoded.
		if len(k) > 3 && k[0] == "providers" && k[2] == "params" {
			continue
		}
		unknown = append(unknown, k.String())
	}
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown keys: %s", path, strings.Join(unknown, ", "))
	}
	if err := c.normalize(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

func (c *Config) normalize() error {
	s := &c.Server
	if s.StateDir == "" {
		return errors.New("server.state_dir is required")
	}
	if s.PublicDir == "" {
		s.PublicDir = filepath.Join(s.StateDir, "public")
	}
	if s.Name == "" {
		s.Name = defaultName
	}
	if s.Listen == "" {
		s.Listen = defaultListen
	}
	if s.RetentionDays == 0 {
		s.RetentionDays = defaultRetention
	}
	if s.RetentionDays < 1 {
		return errors.New("server.retention_days must be at least 1")
	}
	if c.Pacing.OpenAlex.Duration == 0 {
		c.Pacing.OpenAlex.Duration = sources.DefaultPacing.OpenAlex
	}
	if c.Pacing.BioRxiv.Duration == 0 {
		c.Pacing.BioRxiv.Duration = sources.DefaultPacing.Rxiv
	}

	if len(c.Providers) == 0 {
		return errors.New("no [providers.<name>] table")
	}
	for name, p := range c.Providers {
		if err := p.Normalize(); err != nil {
			return fmt.Errorf("providers.%s: %w", name, err)
		}
		c.Providers[name] = p
	}
	if c.DefaultProvider == "" && len(c.Providers) == 1 {
		for name := range c.Providers {
			c.DefaultProvider = name
		}
	}
	if _, ok := c.Providers[c.DefaultProvider]; c.DefaultProvider != "" && !ok {
		return fmt.Errorf("default_provider %q is not a configured provider", c.DefaultProvider)
	}

	if len(c.Topics) == 0 {
		return errors.New("no [[topics]]")
	}
	var ids []string
	for i := range c.Topics {
		t := &c.Topics[i]
		if err := c.normalizeTopic(t); err != nil {
			return fmt.Errorf("topic %q: %w", t.ID, err)
		}
		if slices.Contains(ids, t.ID) {
			return fmt.Errorf("topic %q is listed twice", t.ID)
		}
		ids = append(ids, t.ID)
	}
	return nil
}

func (c *Config) normalizeTopic(t *Topic) error {
	switch {
	case !catalog.TopicID.MatchString(t.ID):
		return fmt.Errorf("id must match %s", catalog.TopicID)
	case strings.TrimSpace(t.Name) == "" || strings.TrimSpace(t.Description) == "":
		return errors.New("name and description are required")
	case t.MaxPerDay < 0 || t.MaxLLMRequests < 0:
		return errors.New("max_per_day and max_llm_requests_per_day must be positive")
	case len(t.Sources) == 0:
		return errors.New("no [[topics.sources]]")
	}
	t.Name = catalog.Collapse(t.Name)
	t.Description = catalog.Collapse(t.Description)
	if t.MaxPerDay == 0 {
		t.MaxPerDay = defaultMaxPerDay
	}
	if t.MaxLLMRequests == 0 {
		t.MaxLLMRequests = defaultMaxLLMRequests
	}
	if t.Provider == "" {
		if c.DefaultProvider == "" {
			return errors.New("set provider or default_provider")
		}
		t.Provider = c.DefaultProvider
	}
	if _, ok := c.Providers[t.Provider]; !ok {
		return fmt.Errorf("provider %q is not configured", t.Provider)
	}
	if t.Screening == "" {
		t.Screening = ScreenLLM
		if len(t.Keywords) > 0 {
			t.Screening = ScreenKeywords
		}
	}
	switch t.Screening {
	case ScreenKeywords:
		if len(t.Keywords) == 0 {
			return errors.New(`screening = "keywords" needs keywords`)
		}
	case ScreenLLM, ScreenNone:
	default:
		return fmt.Errorf(`screening must be "keywords", "llm" or "none", not %q`, t.Screening)
	}
	for i := range t.Sources {
		if err := t.Sources[i].Normalize(); err != nil {
			return fmt.Errorf("sources[%d]: %w", i, err)
		}
	}
	return nil
}
