package config_test

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/config"
)

const example = "../../example-config.toml"

func TestTheExampleConfigLoadsWithItsDefaults(t *testing.T) {
	cfg, err := config.Load(example)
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

// TestTheExampleConfigStatesTheDefaultsLoadFillsIn checks every "Default X" in the example config:
// the line after it sets its key to X, and leaving out that line, unless it is commented out,
// loads the same config.
func TestTheExampleConfigStatesTheDefaultsLoadFillsIn(t *testing.T) {
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	want, err := config.Load(example)
	if err != nil {
		t.Fatal(err)
	}
	stated := regexp.MustCompile(`Default ("[^"]*"|[^\s,.]+)`)
	setting := regexp.MustCompile(`^(# )?(\w+) = (.+)$`)
	lines := strings.Split(string(raw), "\n")
	found := 0
	for i, line := range lines[:len(lines)-1] {
		d := stated.FindStringSubmatch(line)
		if d == nil {
			continue
		}
		found++
		s := setting.FindStringSubmatch(lines[i+1])
		switch {
		case s == nil:
			t.Errorf("line %d states a default, and line %d sets no key", i+1, i+2)
		case s[3] != d[1]:
			t.Errorf("line %d states the default %s, and line %d sets %s = %s", i+1, d[1], i+2, s[2], s[3])
		case s[1] == "":
			without := strings.Join(slices.Delete(slices.Clone(lines), i+1, i+2), "\n")
			if got, err := config.Load(write(t, without)); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("leaving out %s loads %+v, %v; want %+v", s[2], got, err, want)
			}
		}
	}
	if found == 0 {
		t.Fatal("the example config states no default")
	}
}

// TestTheExampleConfigShowsEveryKey checks that every key Load reads appears in the example
// config, set, commented out, or as a table.
func TestTheExampleConfigShowsEveryKey(t *testing.T) {
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range keys(reflect.TypeFor[config.Config]()) {
		if !regexp.MustCompile(`(?m)^(# )?` + key + ` = |[\[.]` + key + `[\].]`).Match(raw) {
			t.Errorf("example-config.toml does not show %s", key)
		}
	}
}

// keys returns the TOML keys of a config struct and of every table in it.
func keys(t reflect.Type) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		key := f.Tag.Get("toml")
		if key == "" {
			continue
		}
		out = append(out, key)
		inner := f.Type
		for inner.Kind() == reflect.Map || inner.Kind() == reflect.Slice || inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if inner.Kind() == reflect.Struct {
			out = append(out, keys(inner)...)
		}
	}
	return out
}
