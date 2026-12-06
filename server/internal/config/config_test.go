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
// the line after it sets its key to X, and leaving out that line loads the same config. A default
// inside a commented-out table is loaded with that table switched on.
func TestTheExampleConfigStatesTheDefaultsLoadFillsIn(t *testing.T) {
	raw, err := os.ReadFile(example)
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
		if s == nil {
			t.Errorf("line %d states a default, and line %d sets no key", i+1, i+2)
			continue
		}
		if s[3] != d[1] {
			t.Errorf("line %d states the default %s, and line %d sets %s = %s", i+1, d[1], i+2, s[2], s[3])
		}
		with := switchOn(lines, i+1)
		want, err := config.Load(write(t, strings.Join(with, "\n")))
		if err != nil {
			t.Errorf("line %d: the example with %s set does not load: %v", i+2, s[2], err)
			continue
		}
		without := slices.Delete(slices.Clone(with), i+1, i+2)
		if got, err := config.Load(write(t, strings.Join(without, "\n"))); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("leaving out %s on line %d loads %+v, %v; want %+v", s[2], i+2, got, err, want)
		}
	}
	if found == 0 {
		t.Fatal("the example config states no default")
	}
}

var (
	tableLine = regexp.MustCompile(`^(?:# )?\[\[?([\w.]+)\]\]?$`)
	keyLine   = regexp.MustCompile(`^(?:# )?(\w+) = `)
)

// switchOn uncomments line n. When n sits in a commented-out table, it uncomments every table
// and key line of that commented block, so the key lands in its own table.
func switchOn(lines []string, n int) []string {
	out := slices.Clone(lines)
	start := n
	for start > 0 && !tableLine.MatchString(out[start]) {
		start--
	}
	if !strings.HasPrefix(out[start], "# [") {
		out[n] = strings.TrimPrefix(out[n], "# ")
		return out
	}
	for j := start; j < len(out) && strings.HasPrefix(out[j], "#"); j++ {
		if tableLine.MatchString(out[j]) || keyLine.MatchString(out[j]) {
			out[j] = strings.TrimPrefix(out[j], "# ")
		}
	}
	return out
}

// TestTheExampleConfigShowsEveryKey checks that every key Load reads appears in the example
// config in its own table, set, commented out, or as a table.
func TestTheExampleConfigShowsEveryKey(t *testing.T) {
	raw, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	free := map[string]bool{}
	want := keys(reflect.TypeFor[config.Config](), "", free)
	shown := map[string]bool{}
	table := ""
	for _, line := range strings.Split(string(raw), "\n") {
		if m := tableLine.FindStringSubmatch(line); m != nil {
			// A table under a map, such as [providers.morph], has a name of its choosing.
			table = ""
			for _, seg := range strings.Split(m[1], ".") {
				if free[table] {
					seg = "*"
				}
				table = strings.TrimPrefix(table+"."+seg, ".")
				shown[table] = true
			}
		} else if m := keyLine.FindStringSubmatch(line); m != nil {
			shown[strings.TrimPrefix(table+"."+m[1], ".")] = true
		}
	}
	for _, key := range want {
		if !shown[key] {
			t.Errorf("example-config.toml does not show %s", key)
		}
	}
}

// keys returns the TOML paths of a config struct and of every table in it, with * for a map's
// keys. free collects the paths whose keys are names the operator chooses.
func keys(t reflect.Type, prefix string, free map[string]bool) []string {
	var out []string
	for i := range t.NumField() {
		f := t.Field(i)
		key := f.Tag.Get("toml")
		if key == "" {
			continue
		}
		path := prefix + key
		out = append(out, path)
		inner := f.Type
		if inner.Kind() == reflect.Map {
			free[path] = true
			path += ".*"
		}
		for inner.Kind() == reflect.Map || inner.Kind() == reflect.Slice || inner.Kind() == reflect.Pointer {
			inner = inner.Elem()
		}
		if inner.Kind() == reflect.Struct {
			out = append(out, keys(inner, path+".", free)...)
		}
	}
	return out
}

func TestNestedProviderParamsLoadAsWrittenWhileOtherUnknownKeysFail(t *testing.T) {
	params := strings.Replace(minimal, `model = "qwen3:8b"`, `model = "qwen3:8b"
[providers.local.params]
output_config = { effort = "low" }
[providers.local.params.response_format]
type = "json_object"`, 1)
	cfg, err := config.Load(write(t, params))
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.Providers["local"].Params
	want := map[string]any{"output_config": map[string]any{"effort": "low"}, "response_format": map[string]any{"type": "json_object"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("params = %v, want %v", got, want)
	}

	typo := strings.Replace(minimal, `model = "qwen3:8b"`, `model = "qwen3:8b"
[providers.local.parms]
effort = "low"`, 1)
	if _, err := config.Load(write(t, typo)); err == nil || !strings.Contains(err.Error(), "providers.local.parms") {
		t.Errorf("err = %v, want the misspelled table named", err)
	}
}
