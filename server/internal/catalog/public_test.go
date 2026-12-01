package catalog_test

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/serve"
)

var t0 = time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)

// paperDay is the day file of topic ai-safety at date, with one paper per arXiv id.
func paperDay(t *testing.T, date string, ids ...string) []byte {
	t.Helper()
	day := catalog.Day{Schema: catalog.Schema, Topic: "ai-safety", Date: date, Papers: []catalog.Paper{}}
	for _, id := range ids {
		pdf := "https://arxiv.org/pdf/" + id
		day.Papers = append(day.Papers, catalog.Paper{
			ID: "arxiv:" + id, Source: "arxiv", Title: "Paper " + id, Abstract: "An abstract.",
			Authors: []string{"A. Researcher"}, Categories: []string{"cs.LG"}, Published: date,
			URL: "https://arxiv.org/abs/" + id, PDFURL: &pdf, Importance: 5, Tags: []string{"safety"},
			Why: "It matters.", Signals: map[string]float64{},
		})
	}
	raw, err := catalog.Encode(day)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// version is a whole catalog of topic ai-safety: its day files by date.
type version map[string][]byte

func (v version) index() catalog.Index {
	entry := catalog.IndexTopic{ID: "ai-safety", Name: "AI safety", Description: "Safety papers.", Days: []catalog.DayRef{}}
	for _, date := range slices.Backward(slices.Sorted(maps.Keys(v))) {
		var day catalog.Day
		json.Unmarshal(v[date], &day)
		entry.Days = append(entry.Days, catalog.Ref("ai-safety", date, day, v[date]))
	}
	return catalog.Index{Schema: catalog.Schema, Name: "Test Feed", Topics: []catalog.IndexTopic{entry}}
}

// publish makes v the live catalog at now. Day files the live catalog holds as they are carry over.
func publish(pub catalog.Public, now time.Time, v version) error {
	live, err := pub.Open(now)
	if err != nil {
		return err
	}
	changed := map[string][]byte{}
	for date, raw := range v {
		if _, old, err := live.ReadDay("ai-safety", date); err != nil || !bytes.Equal(old, raw) {
			changed[catalog.DayPath("ai-safety", date)] = raw
		}
	}
	return live.Publish(v.index(), changed, func() time.Time { return now })
}

// crash runs publish and stops it at step.
func crash(t *testing.T, pub catalog.Public, step string, now time.Time, v version) {
	t.Helper()
	var stopped any
	func() {
		defer func() { stopped = recover() }()
		publish(catalog.HaltAt(pub, step), now, v)
	}()
	if stopped != catalog.Halted(step) {
		t.Fatalf("publish did not stop at %q (%v)", step, stopped)
	}
}

// download fetches path from h, the way paperfeed serve answers it.
func download(h http.Handler, path string) (int, []byte) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, rec.Body.Bytes()
}

// served checks that the catalog under dir passes the validator and that h serves every day file
// its index lists with the listed hash. It returns the listed day files by date.
func served(t *testing.T, h http.Handler, dir string) version {
	t.Helper()
	if err := catalog.Validate(os.DirFS(dir)); err != nil {
		t.Fatalf("the live catalog fails the contract:\n%v", err)
	}
	code, raw := download(h, "/v1/index.json")
	var idx catalog.Index
	if err := json.Unmarshal(raw, &idx); code != http.StatusOK || err != nil {
		t.Fatalf("index: HTTP %d, %v", code, err)
	}
	got := version{}
	for _, d := range idx.Topics[0].Days {
		code, body := download(h, "/v1/"+d.Path)
		sum := sha256.Sum256(body)
		if code != http.StatusOK || hex.EncodeToString(sum[:]) != d.SHA256 {
			t.Fatalf("%s: HTTP %d with sha256 %x, index lists %s", d.Path, code, sum, d.SHA256)
		}
		got[d.Date] = body
	}
	return got
}

func handler(t *testing.T, dir string) http.Handler {
	t.Helper()
	h, err := serve.Handler(dir)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func equal(a, b version) bool { return maps.EqualFunc(a, b, bytes.Equal) }

// generations lists the generations on disk, and fails on anything an interrupted run left.
func generations(t *testing.T, dir string) []string {
	t.Helper()
	top, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range top {
		if e.Name() != "v1" && e.Name() != ".generations" {
			t.Errorf("%s is left in the public directory", e.Name())
		}
	}
	entries, err := os.ReadDir(filepath.Join(dir, ".generations"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	slices.SortFunc(names, func(a, b string) int { return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b)) })
	return names
}

// Each version leaves out the oldest day of the one before.
func versions(t *testing.T) []version {
	d27 := paperDay(t, "2026-11-27", "2611.00001")
	d28 := paperDay(t, "2026-11-28", "2611.00002")
	d30 := paperDay(t, "2026-11-30", "2611.00005")
	return []version{
		{"2026-11-27": d27, "2026-11-28": d28},
		{"2026-11-28": d28, "2026-11-29": paperDay(t, "2026-11-29", "2611.00003")},
		{"2026-11-29": paperDay(t, "2026-11-29", "2611.00003", "2611.00004"), "2026-11-30": d30},
		{"2026-11-30": d30, "2026-12-01": paperDay(t, "2026-12-01", "2611.00006")},
	}
}

func TestACrashAtAnyStepLeavesOneWholeGenerationLive(t *testing.T) {
	v := versions(t)
	for _, step := range []string{"removing", "written", "validated", "switched"} {
		t.Run(step, func(t *testing.T) {
			pub := catalog.Public{Dir: t.TempDir()}
			h := handler(t, pub.Dir)
			for i, at := range []time.Time{t0, t0.Add(time.Hour)} {
				if err := publish(pub, at, v[i]); err != nil {
					t.Fatal(err)
				}
			}

			// A day after the first generation was replaced, so the run first removes it.
			crash(t, pub, step, t0.Add(26*time.Hour), v[2])

			want := v[1]
			if step == "switched" {
				want = v[2]
			}
			if got := served(t, h, pub.Dir); !equal(got, want) {
				t.Errorf("after a crash at %s, the live days are %v, want %v", step, slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
			}

			if err := publish(pub, t0.Add(27*time.Hour), v[3]); err != nil {
				t.Fatal(err)
			}
			if got := served(t, h, pub.Dir); !equal(got, v[3]) {
				t.Errorf("the next run's live days are %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(v[3])))
			}
			// 2026-11-28 left the index less than a day ago, whichever run took it out.
			if code, body := download(h, "/v1/topics/ai-safety/2026-11-28.json"); code != http.StatusOK || !bytes.Equal(body, v[1]["2026-11-28"]) {
				t.Errorf("2026-11-28: HTTP %d, want its bytes for a day after it left the index", code)
			}
			generations(t, pub.Dir)
		})
	}
}

func TestAGenerationThatFailsTheValidatorNeverGoesLive(t *testing.T) {
	v := versions(t)
	pub := catalog.Public{Dir: t.TempDir()}
	h := handler(t, pub.Dir)
	if err := publish(pub, t0, v[0]); err != nil {
		t.Fatal(err)
	}
	live, err := pub.Open(t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	idx := v[1].index()
	idx.Topics[0].Days[0].SHA256 = strings.Repeat("0", 64)

	err = live.Publish(idx, map[string][]byte{"topics/ai-safety/2026-11-29.json": v[1]["2026-11-29"]}, func() time.Time { return t0.Add(time.Hour) })

	if err == nil || !strings.Contains(err.Error(), "fails the contract") {
		t.Errorf("Publish = %v, want the validator's verdict", err)
	}
	if got := served(t, h, pub.Dir); !equal(got, v[0]) {
		t.Errorf("live days are %v, want the first version's", slices.Sorted(maps.Keys(got)))
	}
	if err := publish(pub, t0.Add(2*time.Hour), v[1]); err != nil {
		t.Fatal(err)
	}
	if got := served(t, h, pub.Dir); !equal(got, v[1]) {
		t.Errorf("live days are %v, want the second version's", slices.Sorted(maps.Keys(got)))
	}
	if got := generations(t, pub.Dir); !slices.Equal(got, []string{"1", "2"}) {
		t.Errorf("generations %v, want the rejected one gone", got)
	}
}

func TestAReplacedGenerationGoesAfterTheGraceAndNotBefore(t *testing.T) {
	v := versions(t)
	pub := catalog.Public{Dir: t.TempDir()}
	h := handler(t, pub.Dir)
	replaced := t0.Add(time.Hour)
	for i, at := range []time.Time{t0, replaced, replaced.Add(catalog.Grace - time.Second)} {
		if err := publish(pub, at, v[i]); err != nil {
			t.Fatal(err)
		}
	}
	if code, _ := download(h, "/v1/topics/ai-safety/2026-11-27.json"); code != http.StatusOK {
		t.Errorf("2026-11-27, out of the index since %v, is HTTP %d before the grace ends", replaced, code)
	}
	if got := generations(t, pub.Dir); !slices.Equal(got, []string{"1", "2", "3"}) {
		t.Errorf("generations %v, want all three a second before the first one's grace ends", got)
	}

	if err := publish(pub, replaced.Add(catalog.Grace), v[3]); err != nil {
		t.Fatal(err)
	}

	if code, _ := download(h, "/v1/topics/ai-safety/2026-11-27.json"); code != http.StatusNotFound {
		t.Errorf("2026-11-27 is HTTP %d once its grace ended, want 404", code)
	}
	if got := generations(t, pub.Dir); !slices.Equal(got, []string{"2", "3", "4"}) {
		t.Errorf("generations %v, want the first one gone", got)
	}
}

// plain writes v as a v1 directory the way servers before generations kept the catalog.
func plain(t *testing.T, dir string, v version) {
	t.Helper()
	idx := v.index()
	idx.GeneratedAt = t0.Add(-time.Hour).Format(time.RFC3339)
	raw, err := catalog.Encode(idx)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"index.json": raw}
	for date, day := range v {
		files[catalog.DayPath("ai-safety", date)] = day
	}
	for path, data := range files {
		path = filepath.Join(dir, "v1", filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAPlainV1DirectoryBecomesAGenerationWithoutAGap(t *testing.T) {
	v := versions(t)
	for _, step := range []string{"validated", "switched", "none"} {
		t.Run(step, func(t *testing.T) {
			pub := catalog.Public{Dir: t.TempDir()}
			plain(t, pub.Dir, v[0])
			h := handler(t, pub.Dir)

			if step == "none" {
				if err := publish(pub, t0, v[1]); err != nil {
					t.Fatal(err)
				}
			} else {
				crash(t, pub, step, t0, v[1])
			}

			want := v[1]
			if step == "validated" {
				want = v[0]
			}
			if got := served(t, h, pub.Dir); !equal(got, want) {
				t.Errorf("live days are %v, want %v", slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want)))
			}
			if err := publish(pub, t0.Add(time.Hour), v[2]); err != nil {
				t.Fatal(err)
			}
			if got := served(t, h, pub.Dir); !equal(got, v[2]) {
				t.Errorf("live days are %v, want the third version's", slices.Sorted(maps.Keys(got)))
			}
			if info, err := os.Lstat(filepath.Join(pub.Dir, "v1")); err != nil || info.Mode().Type() != os.ModeSymlink {
				t.Errorf("v1 is %v (%v), want a symlink", info, err)
			}
			// 2026-11-27 was listed only by the plain directory's index, under a day ago.
			if code, body := download(h, "/v1/topics/ai-safety/2026-11-27.json"); code != http.StatusOK || !bytes.Equal(body, v[0]["2026-11-27"]) {
				t.Errorf("2026-11-27: HTTP %d, want its bytes for a day after it left the index", code)
			}
			generations(t, pub.Dir)
		})
	}
}
