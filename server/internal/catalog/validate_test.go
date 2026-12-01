package catalog_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

// examples is the contract's example catalog, which both server and client test against.
var examples = os.DirFS("../../../docs/examples")

func TestTheContractExamplesAreValid(t *testing.T) {
	if err := catalog.Validate(examples); err != nil {
		t.Fatal(err)
	}
}

// load copies the examples into memory so a test can break one rule.
func load(t *testing.T) fstest.MapFS {
	t.Helper()
	m := fstest.MapFS{}
	err := fs.WalkDir(examples, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(examples, path)
		m[path] = &fstest.MapFile{Data: data}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func edit(t *testing.T, m fstest.MapFS, path string, change func(doc map[string]any)) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(m[path].Data, &doc); err != nil {
		t.Fatal(err)
	}
	change(doc)
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	m[path] = &fstest.MapFile{Data: data}
}

// rehash updates the index's hashes, so a test breaks only the rule it means to.
func rehash(t *testing.T, m fstest.MapFS) {
	edit(t, m, "v1/index.json", func(idx map[string]any) {
		for _, topic := range idx["topics"].([]any) {
			for _, d := range topic.(map[string]any)["days"].([]any) {
				day := d.(map[string]any)
				sum := sha256.Sum256(m["v1/"+day["path"].(string)].Data)
				day["sha256"] = hex.EncodeToString(sum[:])
			}
		}
	})
}

const safetyDay = "v1/topics/ai-safety/2026-11-29.json"

func firstPaper(doc map[string]any) map[string]any {
	return doc["papers"].([]any)[0].(map[string]any)
}

func TestRejectsCatalogsThatBreakTheContract(t *testing.T) {
	cases := []struct {
		name   string
		want   string
		change func(t *testing.T, m fstest.MapFS)
	}{
		{"a day file changed after indexing", "sha256", func(t *testing.T, m fstest.MapFS) {
			m[safetyDay].Data = append(m[safetyDay].Data, ' ')
		}},
		{"another schema", "schema", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) { d["schema"] = 2 })
		}},
		{"a topic id with capitals", "does not match", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) {
				d["topics"].([]any)[0].(map[string]any)["id"] = "AI_Safety"
			})
		}},
		{"days oldest first", "newest first", func(t *testing.T, m fstest.MapFS) {
			m["v1/topics/ai-safety/2026-11-30.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(m[safetyDay].Data), "2026-11-29", "2026-11-30", 1))}
			edit(t, m, safetyDay, func(d map[string]any) { d["papers"] = []any{} })
			edit(t, m, "v1/index.json", func(d map[string]any) {
				topic := d["topics"].([]any)[0].(map[string]any)
				days := topic["days"].([]any)
				days[0].(map[string]any)["count"] = 0
				topic["days"] = append(days, map[string]any{"date": "2026-11-30", "path": "topics/ai-safety/2026-11-30.json", "count": 2})
			})
			rehash(t, m)
		}},
		{"a wrong count", "count", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) {
				d["topics"].([]any)[0].(map[string]any)["days"].([]any)[0].(map[string]any)["count"] = 3
			})
		}},
		{"importance out of range", "importance", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["importance"] = 11 })
			rehash(t, m)
		}},
		{"a fractional importance", "importance", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["importance"] = 7.5 })
			rehash(t, m)
		}},
		{"an arXiv version suffix", "version", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["id"] = "arxiv:2611.33515v2" })
			rehash(t, m)
		}},
		{"a missing pdfUrl", "pdfUrl", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { delete(firstPaper(d), "pdfUrl") })
			rehash(t, m)
		}},
		{"an uppercase tag", "tag", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["tags"] = []any{"Refusal"} })
			rehash(t, m)
		}},
		{"nine tags", "tags", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) {
				firstPaper(d)["tags"] = []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"}
			})
			rehash(t, m)
		}},
		{"authors as null", "authors", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["authors"] = nil })
			rehash(t, m)
		}},
		{"a title with a newline", "title", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { firstPaper(d)["title"] = "Two\nlines" })
			rehash(t, m)
		}},
		{"a paper on two days of one topic", "already appears", func(t *testing.T, m fstest.MapFS) {
			m["v1/topics/ai-safety/2026-11-28.json"] = &fstest.MapFile{Data: []byte(strings.Replace(string(m[safetyDay].Data), "2026-11-29", "2026-11-28", 1))}
			edit(t, m, "v1/index.json", func(d map[string]any) {
				topic := d["topics"].([]any)[0].(map[string]any)
				topic["days"] = append(topic["days"].([]any), map[string]any{"date": "2026-11-28", "path": "topics/ai-safety/2026-11-28.json", "count": 2})
			})
			rehash(t, m)
		}},
		{"a day without count", "count is missing", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { d["papers"] = []any{} })
			edit(t, m, "v1/index.json", func(d map[string]any) {
				delete(d["topics"].([]any)[0].(map[string]any)["days"].([]any)[0].(map[string]any), "count")
			})
			rehash(t, m)
		}},
		{"a key in another case", "count is missing", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) {
				day := d["topics"].([]any)[0].(map[string]any)["days"].([]any)[0].(map[string]any)
				day["Count"] = day["count"]
				delete(day, "count")
			})
		}},
		{"a paper without abstract", "abstract is missing", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { delete(firstPaper(d), "abstract") })
			rehash(t, m)
		}},
		{"a schema as text", "schema must be integer", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) { d["schema"] = "1" })
		}},
		{"an uppercase sha256", "lowercase hex", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) {
				day := d["topics"].([]any)[0].(map[string]any)["days"].([]any)[0].(map[string]any)
				day["sha256"] = strings.ToUpper(day["sha256"].(string))
			})
		}},
		{"no topics array", "topics is missing", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) { delete(d, "topics") })
		}},
		{"papers as an object", "papers must be array", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, safetyDay, func(d map[string]any) { d["papers"] = map[string]any{} })
			rehash(t, m)
		}},
		{"a path that is not the day's own", "path should be", func(t *testing.T, m fstest.MapFS) {
			edit(t, m, "v1/index.json", func(d map[string]any) {
				d["topics"].([]any)[0].(map[string]any)["days"].([]any)[0].(map[string]any)["path"] = "topics/ai-safety/./2026-11-29.json"
			})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := load(t)
			c.change(t, m)
			err := catalog.Validate(m)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Validate = %v, want an error about %q", err, c.want)
			}
		})
	}
}

func TestCleanMendsWhatItCanAndRejectsAPaperWithoutAWebURL(t *testing.T) {
	ftp := "ftp://example.org/x.pdf"
	c := catalog.Candidate{
		ID: "arxiv:2611.00001", Source: "arxiv", Title: " A\ttitle ", Authors: []string{" Ada  Lovelace ", " "},
		Published: "2026-11-27", URL: "https://arxiv.org/abs/2611.00001", PDFURL: &ftp,
	}
	got, err := c.Clean()
	if err != nil || got.Title != "A title" || len(got.Authors) != 1 || got.Authors[0] != "Ada Lovelace" || got.PDFURL != nil {
		t.Errorf("Clean = %+v, %v; want the title and authors collapsed and the FTP link gone", got, err)
	}

	c.URL = "arxiv.org/abs/2611.00001"
	if _, err := c.Clean(); err == nil {
		t.Error("Clean kept a paper whose url is not an http(s) URL")
	}
}
