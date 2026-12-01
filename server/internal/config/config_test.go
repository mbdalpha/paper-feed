package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/config"
)

func TestTheExampleConfigLoadsWithItsDefaults(t *testing.T) {
	cfg, err := config.Load("../../example-config.toml")
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Server.PublicDir != "/var/lib/paperfeed/public" || cfg.Server.RetentionDays != 30 {
		t.Errorf("server = %+v", cfg.Server)
	}
	morph := cfg.Providers["morph"]
	if morph.BaseURL != "https://api.morphllm.com/v1" || morph.Model != "morph-dsv41flash" || morph.Timeout.Duration != 150*time.Second {
		t.Errorf("morph = %+v", morph)
	}
	var ids []string
	for _, topic := range cfg.Topics {
		ids = append(ids, topic.ID)
		if topic.Provider != "morph" {
			t.Errorf("topic %s uses provider %q", topic.ID, topic.Provider)
		}
	}
	if strings.Join(ids, ",") != "ai-safety,ml-systems,neuroscience" {
		t.Errorf("topics = %v", ids)
	}
	if cfg.Topics[0].Screening != config.ScreenKeywords || cfg.Topics[1].Screening != config.ScreenLLM {
		t.Errorf("screening = %q, %q", cfg.Topics[0].Screening, cfg.Topics[1].Screening)
	}
	if s := cfg.Topics[0].Sources[0]; s.LookbackDays != 5 || s.BaseURL != "https://export.arxiv.org/api" {
		t.Errorf("arxiv source = %+v", s)
	}
}

const minimal = `
[server]
state_dir = "/tmp/pf"

[providers.local]
type = "openai"
base_url = "http://127.0.0.1:11434/v1"
model = "qwen3:8b"

[[topics]]
id = "cond-mat"
name = "Condensed matter"
description = "Strongly correlated electrons."

[[topics.sources]]
type = "arxiv"
categories = ["cond-mat.str-el"]
`

func write(t *testing.T, body string) string {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestAMinimalConfigGetsDefaults(t *testing.T) {
	cfg, err := config.Load(write(t, minimal))
	if err != nil {
		t.Fatal(err)
	}
	topic := cfg.Topics[0]
	if cfg.DefaultProvider != "local" || topic.Provider != "local" || topic.MaxPerDay != 60 || topic.Screening != config.ScreenLLM {
		t.Errorf("config = %+v, topic = %+v", cfg, topic)
	}
	if cfg.Server.Name != "Paper Feed" || cfg.Server.Listen != "127.0.0.1:8080" || cfg.Server.PublicDir != "/tmp/pf/public" {
		t.Errorf("server = %+v", cfg.Server)
	}
	if p := cfg.Pacing.Sources(); p.OpenAlex != time.Second || p.Rxiv != time.Second {
		t.Errorf("pacing = %+v", p)
	}
}

func TestTopicsCanChooseTheirOwnProviderModelAndCredential(t *testing.T) {
	cfg, err := config.Load(write(t, `default_provider = "local"

[providers.hosted]
type = "anthropic"
model = "operator-chosen-model"
api_key_file = "$CREDENTIALS_DIRECTORY/hosted"
`+minimal+`
[[topics]]
id = "astronomy"
name = "Astronomy"
description = "Exoplanets and stellar systems."
provider = "hosted"

[[topics.sources]]
type = "arxiv"
categories = ["astro-ph.EP"]
`))
	if err != nil {
		t.Fatal(err)
	}
	selected := cfg.Providers[cfg.Topics[1].Provider]
	if cfg.Topics[0].Provider != "local" || cfg.Topics[1].Provider != "hosted" ||
		selected.Model != "operator-chosen-model" || selected.APIKeyFile != "$CREDENTIALS_DIRECTORY/hosted" {
		t.Fatal("expected independent provider, model, and credential settings for the second topic")
	}
}

func TestPacingCanBeSlowed(t *testing.T) {
	cfg, err := config.Load(write(t, "[pacing]\nbiorxiv = \"5s\"\n"+minimal))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Pacing.Sources(); p.OpenAlex != time.Second || p.Rxiv != 5*time.Second {
		t.Errorf("pacing = %+v", p)
	}
}

func TestRejectsConfigsThatCannotWork(t *testing.T) {
	cases := map[string]struct{ old, new, want string }{
		"a typo":                {`model = "qwen3:8b"`, "model = \"qwen3:8b\"\nmodle = \"x\"", "unknown keys"},
		"a bad topic id":        {`id = "cond-mat"`, `id = "Cond_Mat"`, "id must match"},
		"an unknown provider":   {`description = "Strongly correlated electrons."`, "description = \"x\"\nprovider = \"nope\"", "not configured"},
		"keywords screening":    {`description = "Strongly correlated electrons."`, "description = \"x\"\nscreening = \"keywords\"", "needs keywords"},
		"a field arxiv ignores": {`categories = ["cond-mat.str-el"]`, "categories = [\"x\"]\nsearch = \"y\"", "take no search"},
		"no state dir":          {`state_dir = "/tmp/pf"`, ``, "state_dir"},
		"an integer timeout":    {`model = "qwen3:8b"`, "model = \"qwen3:8b\"\ntimeout = 150", "timeout"},
		"a key inline":          {`model = "qwen3:8b"`, "model = \"qwen3:8b\"\napi_key = \"sk-x\"", "unknown keys"},
		"zero retention":        {`state_dir = "/tmp/pf"`, "state_dir = \"/tmp/pf\"\nretention_days = -1", "retention_days"},
		"an unknown screening":  {`description = "Strongly correlated electrons."`, "description = \"x\"\nscreening = \"vibes\"", "screening"},
	}
	for name, c := range cases {
		_, err := config.Load(write(t, strings.Replace(minimal, c.old, c.new, 1)))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want one about %q", name, err, c.want)
		}
	}
}

func TestADuplicateTopicIsRejected(t *testing.T) {
	topic := minimal[strings.Index(minimal, "[[topics]]"):]
	if _, err := config.Load(write(t, minimal+topic)); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("err = %v", err)
	}
}
