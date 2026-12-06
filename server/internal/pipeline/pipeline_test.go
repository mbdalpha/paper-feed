package pipeline_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/config"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/pipeline"
)

var morning = time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)

type entry struct{ id, title, abstract, published string }

func recent(first, count int) []entry {
	var out []entry
	for i := first; i < first+count; i++ {
		out = append(out, entry{
			id: fmt.Sprintf("2611.%05d", i), title: fmt.Sprintf("Paper %d", i),
			abstract: "a language model safety study", published: "2026-11-27",
		})
	}
	return out
}

// world answers like arXiv and an OpenAI-compatible LLM. Rating batches run concurrently, so
// everything it records is guarded by mu.
type world struct {
	mu      sync.Mutex
	papers  map[string][]entry // arXiv entries by category
	down    map[string]bool    // categories whose requests fail with HTTP 500
	skip    map[string]bool    // titles every rating reply leaves out
	nan     map[string]bool    // titles every rating reply scores NaN
	silent  bool               // rating replies rate nothing
	llmDown bool               // LLM requests fail with HTTP 500
	prose   bool               // screening replies hold no list
	asked   int                // LLM requests received
	batches [][]string         // titles of each rating request
	screens [][]string         // titles of each screening request
	pick    func(titles []string, want int) []int
	during  func() // runs while an LLM request is in flight
	raw     string // when set, every LLM reply is these bytes as they are
	keyFile string // the provider's api_key_file, when set
	arxiv   *httptest.Server
	llm     *httptest.Server
}

var label = regexp.MustCompile(`(?m)^\[(\d+)\] (.+)$`)
var category = regexp.MustCompile(`cat:([a-zA-Z.\-]+)`)

func newWorld(t *testing.T) *world {
	w := &world{papers: map[string][]entry{}, down: map[string]bool{}, skip: map[string]bool{}, nan: map[string]bool{}}
	w.arxiv = httptest.NewServer(http.HandlerFunc(w.serveArxiv))
	w.llm = httptest.NewServer(http.HandlerFunc(w.serveLLM))
	t.Cleanup(w.arxiv.Close)
	t.Cleanup(w.llm.Close)
	return w
}

func (w *world) set(cat string, papers []entry) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.papers[cat] = papers
}

func (w *world) serveArxiv(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	cat := category.FindStringSubmatch(r.URL.Query().Get("search_query"))[1]
	if w.down[cat] {
		http.Error(rw, "down", http.StatusInternalServerError)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<feed xmlns="http://www.w3.org/2005/Atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/"><opensearch:totalResults>%d</opensearch:totalResults>`, len(w.papers[cat]))
	for _, e := range w.papers[cat] {
		fmt.Fprintf(&b, `<entry><id>http://arxiv.org/abs/%sv2</id><published>%sT10:00:00Z</published><title>%s</title><summary>%s</summary><author><name>Ada Lovelace</name></author><category term="%s"/></entry>`,
			e.id, e.published, e.title, e.abstract, cat)
	}
	b.WriteString(`</feed>`)
	io.WriteString(rw, b.String())
}

func (w *world) serveLLM(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		Messages []struct{ Content string } `json:"messages"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	if w.during != nil {
		w.during()
	}
	w.mu.Lock()
	w.asked++
	down := w.llmDown
	w.mu.Unlock()
	if w.raw != "" {
		conn, buf, _ := rw.(http.Hijacker).Hijack()
		buf.WriteString(w.raw)
		buf.Flush()
		conn.Close()
		return
	}
	if down {
		http.Error(rw, "down", http.StatusInternalServerError)
		return
	}
	prompt := req.Messages[0].Content
	var titles []string
	for _, m := range label.FindAllStringSubmatch(prompt, -1) {
		titles = append(titles, m[2])
	}
	w.mu.Lock()
	var content string
	if strings.Contains(prompt, `{"ids"`) {
		w.screens = append(w.screens, titles)
		var want int
		fmt.Sscanf(prompt[strings.Index(prompt, "Pick up to "):], "Pick up to %d", &want)
		if w.prose {
			content = "None of these titles fit the topic."
		} else {
			ids, _ := json.Marshal(w.pick(titles, want))
			content = fmt.Sprintf(`Here you go: {"ids": %s}`, ids)
		}
	} else {
		w.batches = append(w.batches, titles)
		var rated []string
		for i, title := range titles {
			importance := fmt.Sprint(len(title)%10 + 1)
			if w.nan[title] {
				importance = `"NaN"`
			}
			if !w.silent && !w.skip[title] {
				rated = append(rated, fmt.Sprintf(`{"id": %d, "importance": %s, "tags": ["Topic Tag", "kv_cache"], "why": "Why %s."}`, i+1, importance, title))
			}
		}
		content = "```json\n{\"papers\": [" + strings.Join(rated, ", ") + "]}\n```"
	}
	w.mu.Unlock()
	json.NewEncoder(rw).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": content}}}})
}

func (w *world) ratedTitles() [][]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.batches)
}

// topic is a [[topics]] table whose arXiv source reads category cat.
func (w *world) topic(id, cat, extra string) string {
	return fmt.Sprintf(`
[[topics]]
id = %q
name = "Topic %s"
description = "Papers about %s."
%s
[[topics.sources]]
type = "arxiv"
categories = [%q]
base_url = %q
`, id, id, id, extra, cat, w.arxiv.URL)
}

type run struct {
	cfg    *config.Config
	public string
	state  string
}

func (w *world) config(t *testing.T, topics ...string) run {
	return w.configIn(t, t.TempDir(), topics...)
}

// configIn writes a config whose state lives in dir, so two configs can share it.
func (w *world) configIn(t *testing.T, dir string, topics ...string) run {
	body := fmt.Sprintf(`
[server]
name = "Test Feed"
state_dir = %q
retention_days = 3

[providers.mock]
type = "openai"
base_url = %q
model = "mock-1"
max_concurrency = 2
api_key_file = %q
`, filepath.Join(dir, "state"), w.llm.URL, w.keyFile) + strings.Join(topics, "")
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return run{cfg: cfg, public: cfg.Server.PublicDir, state: cfg.Server.StateDir}
}

func (r run) refresh(t *testing.T, at time.Time) error {
	t.Helper()
	return r.refreshWith(t, func() time.Time { return at }, io.Discard)
}

// refreshWith runs a refresh that reads the time from now and logs to log.
func (r run) refreshWith(t *testing.T, now func() time.Time, log io.Writer) error {
	t.Helper()
	client := httpx.New("paperfeed-test")
	client.Sleep = func(ctx context.Context, d time.Duration) error { return ctx.Err() }
	runner := pipeline.New(r.cfg, client, slog.New(slog.NewTextHandler(log, nil)))
	runner.Now = now
	return runner.Refresh(context.Background())
}

// day reads a served day file.
func (r run) day(t *testing.T, topic, date string) catalog.Day {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.public, "v1", filepath.FromSlash(catalog.DayPath(topic, date))))
	if err != nil {
		t.Fatal(err)
	}
	var day catalog.Day
	if err := json.Unmarshal(raw, &day); err != nil {
		t.Fatal(err)
	}
	return day
}

func (r run) index(t *testing.T) catalog.Index {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(r.public, "v1", "index.json"))
	if err != nil {
		t.Fatal(err)
	}
	var idx catalog.Index
	if err := json.Unmarshal(raw, &idx); err != nil {
		t.Fatal(err)
	}
	return idx
}

// snapshot reads every file served under dir/v1.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	dir = filepath.Join(dir, "v1") + string(filepath.Separator)
	files := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		files[strings.TrimPrefix(path, dir)] = string(data)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func ids(papers []catalog.Paper) []string {
	var out []string
	for _, p := range papers {
		out = append(out, p.ID)
	}
	slices.Sort(out)
	return out
}

func TestRefreshPublishesACatalogThatPassesTheContractValidator(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 3))
	w.set("cs.CL", recent(10, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", `screening = "none"`))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatalf("output fails the contract:\n%v", err)
	}
	day := r.day(t, "ai-safety", "2026-11-29")
	if got, want := ids(day.Papers), []string{"arxiv:2611.00001", "arxiv:2611.00002", "arxiv:2611.00003"}; !slices.Equal(got, want) {
		t.Errorf("ai-safety papers = %v, want %v", got, want)
	}
	p := day.Papers[0]
	if p.URL != "https://arxiv.org/abs/"+strings.TrimPrefix(p.ID, "arxiv:") || p.PDFURL == nil || !slices.Equal(p.Tags, []string{"topic tag", "kv cache"}) {
		t.Errorf("paper = %+v", p)
	}
	for i := 1; i < len(day.Papers); i++ {
		if day.Papers[i-1].Importance < day.Papers[i].Importance {
			t.Errorf("papers are not sorted by importance: %v", day.Papers)
		}
	}
	idx := r.index(t)
	if idx.Name != "Test Feed" || len(idx.Topics) != 2 || idx.Topics[0].ID != "ai-safety" || idx.Topics[1].Days[0].Count != 2 {
		t.Errorf("index = %+v", idx)
	}
}

func TestASecondRunTheSameDayNeitherDuplicatesNorRerates(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 4))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, r.public)
	batches := len(w.ratedTitles())

	if err := r.refresh(t, morning.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if got := len(w.ratedTitles()); got != batches {
		t.Errorf("the second run sent %d more rating requests", got-batches)
	}
	if after := snapshot(t, r.public); !maps(before, after) {
		t.Errorf("the second run changed the catalog:\nbefore %v\nafter  %v", before, after)
	}
}

func maps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestALaterRunTheSameDayAppendsOnlyNewPapersToTodaysFile(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	firstHash := r.index(t).Topics[0].Days[0].SHA256

	w.set("cs.LG", recent(1, 3))
	if err := r.refresh(t, morning.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if got, want := ids(r.day(t, "ai-safety", "2026-11-29").Papers), []string{"arxiv:2611.00001", "arxiv:2611.00002", "arxiv:2611.00003"}; !slices.Equal(got, want) {
		t.Errorf("papers = %v, want %v", got, want)
	}
	batches := w.ratedTitles()
	if got := batches[len(batches)-1]; !slices.Equal(got, []string{"Paper 3"}) {
		t.Errorf("the second run rated %v, want only the new paper", got)
	}
	if day := r.index(t).Topics[0].Days[0]; day.SHA256 == firstHash || day.Count != 3 {
		t.Errorf("index day = %+v, want a new hash and 3 papers", day)
	}
	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatal(err)
	}
}

func TestRatesAtMostTheDailyCapAndTheRestTheNextDay(t *testing.T) {
	w := newWorld(t)
	papers := recent(1, 5)
	papers[4].published = "2026-11-28"
	w.set("cs.LG", papers)
	r := w.config(t, w.topic("ai-safety", "cs.LG", `max_per_day = 2
screening = "none"`))

	for _, at := range []time.Time{morning, morning.Add(time.Hour)} {
		if err := r.refresh(t, at); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := ids(r.day(t, "ai-safety", "2026-11-29").Papers), []string{"arxiv:2611.00001", "arxiv:2611.00005"}; !slices.Equal(got, want) {
		t.Errorf("first day = %v, want the newest paper and then the lowest id", got)
	}
	if got := len(w.ratedTitles()); got != 1 {
		t.Errorf("sent %d rating requests on the first day, want 1", got)
	}

	if err := r.refresh(t, morning.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(r.day(t, "ai-safety", "2026-11-30").Papers), []string{"arxiv:2611.00002", "arxiv:2611.00003"}; !slices.Equal(got, want) {
		t.Errorf("second day = %v, want %v", got, want)
	}
}

func TestSavesTheValidEntriesOfAPartialReplyAndResendsTheRestAtMostThreeTimes(t *testing.T) {
	w := newWorld(t)
	papers := recent(1, 4)
	w.skip["Paper 1"] = true
	w.nan["Paper 2"] = true
	w.set("cs.LG", papers)
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(r.day(t, "ai-safety", "2026-11-29").Papers), []string{"arxiv:2611.00003", "arxiv:2611.00004"}; !slices.Equal(got, want) {
		t.Errorf("published %v, want %v", got, want)
	}
	// Each later run brings one new paper, so its batch is not all left out.
	for i, at := range []time.Time{morning.Add(time.Hour), morning.Add(2 * time.Hour), morning.Add(3 * time.Hour)} {
		w.set("cs.LG", append(slices.Clone(papers), recent(10+i, 1)...))
		if err := r.refresh(t, at); err != nil {
			t.Fatal(err)
		}
	}

	var sent [][]string
	for _, b := range w.ratedTitles() {
		sent = append(sent, slices.Sorted(slices.Values(b)))
	}
	want := [][]string{
		{"Paper 1", "Paper 2", "Paper 3", "Paper 4"},
		{"Paper 1", "Paper 10", "Paper 2"},
		{"Paper 1", "Paper 11", "Paper 2"},
		{"Paper 12"},
	}
	if !slices.EqualFunc(sent, want, slices.Equal) {
		t.Errorf("rating requests = %v, want %v", sent, want)
	}
}

func TestAReplyThatRatesNoneOfItsBatchFailsTheBatchWithoutUsingUpAttempts(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 3))
	w.silent = true
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))

	for i := range 4 {
		if err := r.refresh(t, morning.Add(time.Duration(i)*time.Hour)); err == nil {
			t.Fatal("refresh succeeded with a reply that rated nothing")
		}
	}
	if got := len(w.ratedTitles()); got != 4 {
		t.Errorf("sent %d rating requests in 4 runs, want 4: an empty reply must not use up attempts", got)
	}

	w.silent = false
	if err := r.refresh(t, morning.Add(5*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := len(r.day(t, "ai-safety", "2026-11-29").Papers); got != 3 {
		t.Errorf("published %d papers once the replies recovered, want 3", got)
	}
}

func TestOneFailingTopicLeavesTheOthersAndTheIndexIntact(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	before := r.index(t).Topics[0]

	w.down["cs.LG"] = true
	w.set("cs.CL", recent(10, 3))
	err := r.refresh(t, morning.AddDate(0, 0, 1))

	if err == nil || !strings.Contains(err.Error(), "ai-safety") {
		t.Errorf("refresh error = %v, want one naming ai-safety", err)
	}
	if got := len(r.day(t, "ml-systems", "2026-11-30").Papers); got != 1 {
		t.Errorf("ml-systems published %d papers on the second day, want 1", got)
	}
	idx := r.index(t)
	if len(idx.Topics) != 2 || !slices.Equal(idx.Topics[0].Days, before.Days) || len(idx.Topics[1].Days) != 2 {
		t.Errorf("index = %+v, want ai-safety's entry as it was %+v", idx, before)
	}
	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatal(err)
	}
}

func TestARunThatStopsBeforeSavingStateRatesNothingTwice(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(r.state, "topics", "ai-safety.json")
	saved, err := os.ReadFile(state)
	if err != nil {
		t.Fatal(err)
	}
	w.set("cs.LG", recent(1, 3))
	if err := r.refresh(t, morning.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// As if the run had stopped once its generation went live, before it saved the state.
	if err := os.WriteFile(state, saved, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := r.refresh(t, morning.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	if got := w.ratedTitles(); len(got) != 2 {
		t.Errorf("rating requests %v, want none after the second run", got)
	}
	if got := ids(r.day(t, "ai-safety", "2026-11-29").Papers); len(got) != 3 {
		t.Errorf("published %v, want the 3 papers once each", got)
	}
}

// dates lists the topic's served day files, newest first.
func (r run) dates(t *testing.T, topic string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.public, "v1", "topics", topic))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	var dates []string
	for _, e := range entries {
		dates = append(dates, strings.TrimSuffix(e.Name(), ".json"))
	}
	slices.Reverse(dates)
	return dates
}

func TestADayLeavesTheIndexAfterTheRetentionWindowAndTheDiskADayLater(t *testing.T) {
	w := newWorld(t)
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	for day := range 4 {
		w.set("cs.LG", recent(day+1, 1))
		if err := r.refresh(t, morning.AddDate(0, 0, day)); err != nil {
			t.Fatal(err)
		}
	}

	if days := r.index(t).Topics[0].Days; len(days) != 3 || days[2].Date != "2026-11-30" {
		t.Errorf("index days = %+v, want the last 3 days", days)
	}
	if got, want := r.dates(t, "ai-safety"), []string{"2026-12-02", "2026-12-01", "2026-11-30", "2026-11-29"}; !slices.Equal(got, want) {
		t.Errorf("day files = %v, want %v: a reader of the old index may still fetch the oldest", got, want)
	}

	w.set("cs.LG", recent(5, 1))
	if err := r.refresh(t, morning.AddDate(0, 0, 4)); err != nil {
		t.Fatal(err)
	}
	if got, want := r.dates(t, "ai-safety"), []string{"2026-12-03", "2026-12-02", "2026-12-01", "2026-11-30"}; !slices.Equal(got, want) {
		t.Errorf("day files = %v, want %v", got, want)
	}
}

func TestPublishesAPaperOnceEvenWhenTheSourceReturnsItAfterItsDayWasPruned(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 1))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	// The day leaves the index on day 10 and the disk a day later.
	for _, day := range []int{10, 11, 12} {
		if err := r.refresh(t, morning.AddDate(0, 0, day)); err != nil {
			t.Fatal(err)
		}
	}

	if got := len(w.ratedTitles()); got != 1 {
		t.Errorf("rated the paper %d times", got)
	}
	if days, files := r.index(t).Topics[0].Days, r.dates(t, "ai-safety"); len(days) != 0 || len(files) != 0 {
		t.Errorf("index days = %+v, day files = %v, want none after pruning", days, files)
	}
}

func TestAWorkPublishedFromOpenAlexIsNotPublishedAgainUnderItsArxivID(t *testing.T) {
	w := newWorld(t)
	var onArxiv atomic.Bool
	openalex := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		landing := "https://journal.example/w7"
		if onArxiv.Load() {
			landing = "https://arxiv.org/abs/2611.00007"
		}
		fmt.Fprintf(rw, `{"meta": {"next_cursor": null}, "results": [{"id": "https://openalex.org/W7", "title": "Paper 7",
			"publication_date": "2026-11-27", "primary_location": {"landing_page_url": %q}}]}`, landing)
	}))
	t.Cleanup(openalex.Close)
	r := w.config(t, fmt.Sprintf(`
[[topics]]
id = "ai-safety"
name = "AI safety"
description = "Papers about AI safety."
screening = "none"
[[topics.sources]]
type = "openalex"
search = "safety"
base_url = %q
`, openalex.URL))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	onArxiv.Store(true)
	if err := r.refresh(t, morning.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}

	if got := w.ratedTitles(); len(got) != 1 {
		t.Errorf("rated %v, want the work once", got)
	}
}

func TestLLMScreeningRatesTheTitlesTheModelPicks(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 6))
	w.pick = func(titles []string, want int) []int {
		var picked []int
		for i, title := range titles {
			if title == "Paper 5" || title == "Paper 2" {
				picked = append(picked, i+1)
			}
		}
		return picked
	}
	r := w.config(t, w.topic("ai-safety", "cs.LG", `max_per_day = 2
screening = "llm"`))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	if got, want := ids(r.day(t, "ai-safety", "2026-11-29").Papers), []string{"arxiv:2611.00002", "arxiv:2611.00005"}; !slices.Equal(got, want) {
		t.Errorf("published %v, want the screened papers %v", got, want)
	}
	if len(w.screens) != 1 || len(w.screens[0]) != 6 {
		t.Errorf("screening requests = %v, want one with all 6 titles", w.screens)
	}
}

func TestKeywordScreeningRatesOnlyPapersThatMentionAKeyword(t *testing.T) {
	w := newWorld(t)
	papers := recent(1, 3)
	papers[0].abstract = "a study of reward hacking and more reward hacking"
	papers[1].abstract = "a protein folding study"
	papers[2].abstract = "one jailbreak"
	w.set("cs.LG", papers)
	r := w.config(t, w.topic("ai-safety", "cs.LG", `keywords = ["Reward Hacking", "jailbreak"]`))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	if got, want := ids(r.day(t, "ai-safety", "2026-11-29").Papers), []string{"arxiv:2611.00001", "arxiv:2611.00003"}; !slices.Equal(got, want) {
		t.Errorf("published %v, want %v", got, want)
	}
}

func TestARefreshThatIsAlreadyRunningBlocksASecondOne(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 1))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	release := make(chan struct{})
	entered := make(chan struct{})
	w.during = func() {
		close(entered)
		<-release
	}
	first := make(chan error)
	go func() { first <- r.refresh(t, morning) }()
	<-entered

	err := r.refresh(t, morning)
	close(release)

	if err == nil || !strings.Contains(err.Error(), "another refresh is running") {
		t.Errorf("second refresh error = %v", err)
	}
	if err := <-first; err != nil {
		t.Errorf("first refresh: %v", err)
	}
}

func TestAFailingTopicStillPrunesItsOldDays(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 1))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	w.down["cs.LG"] = true
	if err := r.refresh(t, morning.AddDate(0, 0, 5)); err == nil {
		t.Fatal("refresh succeeded with its only source down")
	}

	if days := r.index(t).Topics[0].Days; len(days) != 0 {
		t.Errorf("index days = %+v, want the old day pruned", days)
	}
}

func (w *world) requests() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.asked
}

func TestADaysLLMRequestsStayWithinTheBudgetAcrossRetriesAndReruns(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 3))
	w.llmDown = true
	r := w.config(t, w.topic("ai-safety", "cs.LG", `screening = "none"
max_llm_requests_per_day = 3`))

	for i := range 3 {
		if err := r.refresh(t, morning.Add(time.Duration(i)*time.Hour)); err == nil {
			t.Fatal("refresh succeeded with the LLM down")
		}
	}
	if got := w.requests(); got != 3 {
		t.Errorf("sent %d LLM requests in three runs, want the budget of 3", got)
	}

	w.mu.Lock()
	w.llmDown = false
	w.mu.Unlock()
	if err := r.refresh(t, morning.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if got := len(r.day(t, "ai-safety", "2026-11-30").Papers); got != 3 {
		t.Errorf("published %d papers the next day, want 3 once the budget renewed", got)
	}
}

func TestRequestsSentAfterMidnightCountForTheNewDay(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 3))
	w.llmDown = true
	r := w.config(t, w.topic("ai-safety", "cs.LG", `screening = "none"
max_llm_requests_per_day = 3`))
	midnight := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := midnight.Add(-time.Second)
	// The run starts before midnight and its first try crosses it, so only that try is on the 29th.
	w.during = func() {
		mu.Lock()
		defer mu.Unlock()
		now = midnight.Add(time.Second)
	}
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}

	if err := r.refreshWith(t, clock, io.Discard); err == nil {
		t.Fatal("refresh succeeded with the LLM down")
	}
	if err := r.refresh(t, midnight.Add(12*time.Hour)); err == nil {
		t.Fatal("refresh succeeded with the LLM down")
	}

	if got := w.requests() - 1; got != 3 {
		t.Errorf("sent %d LLM requests on 2026-11-30, want its budget of 3", got)
	}
}

func TestNoPieceOfTheProviderKeyReachesTheErrorOrTheLog(t *testing.T) {
	const key = "pfk-3b9XqT7mLw2ZcV8nRy4KdJ6hGs1FpA0e"
	for name, reply := range map[string]string{
		"a malformed redirect": "HTTP/1.1 302 Found\r\nLocation: /%zz" + key[4:24] + "\r\nContent-Length: 0\r\n\r\n",
		"a malformed reply":    "HTTP/1.1 2" + key[10:30] + "\r\n\r\n",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.set("cs.LG", recent(1, 2))
			w.raw = reply
			w.keyFile = filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(w.keyFile, []byte(key+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r := w.config(t, w.topic("ai-safety", "cs.LG", `screening = "none"`))
			var log strings.Builder

			err := r.refreshWith(t, func() time.Time { return morning }, &log)

			if err == nil {
				t.Fatal("refresh succeeded with every LLM reply broken")
			}
			text := err.Error() + "\n" + log.String()
			for i := 0; i+6 <= len(key); i++ {
				if strings.Contains(text, key[i:i+6]) {
					t.Fatalf("the error or the log holds %q, a piece of the key:\n%s", key[i:i+6], text)
				}
			}
		})
	}
}

func TestRefreshDoesNotPublishAKeyEscapedInARating(t *testing.T) {
	const key = "test-key-not-for-the-catalog"
	const escaped = `test\u002dkey-not-for-the-catalog`
	for name, rating := range map[string]string{
		"reason":     `{"id":1,"importance":8,"tags":["example"],"why":"` + escaped + `"}`,
		"tag list":   `{"id":1,"importance":8,"tags":["` + escaped + `"],"why":"Example."}`,
		"tag string": `{"id":1,"importance":8,"tags":"example, ` + escaped + `","why":"Example."}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.set("cs.LG", recent(1, 1))
			body, err := json.Marshal(map[string]any{"choices": []any{map[string]any{
				"message": map[string]string{"content": `{"papers":[` + rating + `]}`},
			}}})
			if err != nil {
				t.Fatal(err)
			}
			w.raw = fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			w.keyFile = filepath.Join(t.TempDir(), "key")
			if err := os.WriteFile(w.keyFile, []byte(key), 0o600); err != nil {
				t.Fatal(err)
			}
			r := w.config(t, w.topic("example", "cs.LG", `screening = "none"`))

			var log strings.Builder
			err = r.refreshWith(t, func() time.Time { return morning }, &log)

			if err == nil || !strings.Contains(err.Error(), "reply contained its API key") {
				t.Fatal("wanted the rating batch to fail with a redacted error")
			}
			if strings.Contains(err.Error()+log.String(), key) {
				t.Fatal("a provider key reached the error or log")
			}
			if _, err := os.Stat(filepath.Join(r.public, "v1", "topics", "example", "2026-11-29.json")); !os.IsNotExist(err) {
				t.Fatal("the rejected rating made it into a day file")
			}
		})
	}
}

func TestLLMScreeningSendsOnlyTheNewestThousandTitles(t *testing.T) {
	w := newWorld(t)
	papers := recent(1, 1200)
	for i := range papers[:200] {
		papers[i].published = "2026-11-24"
	}
	w.set("cs.LG", papers)
	w.pick = func(titles []string, want int) []int { return []int{1} }
	r := w.config(t, w.topic("ai-safety", "cs.LG", `max_per_day = 2
screening = "llm"`))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	var screened []string
	for _, batch := range w.screens {
		screened = append(screened, batch...)
	}
	if len(screened) != 1000 || slices.Contains(screened, "Paper 200") || !slices.Contains(screened, "Paper 201") {
		t.Errorf("screened %d titles, want the 1000 newest", len(screened))
	}
}

func TestAScreeningReplyWithoutAListFailsInsteadOfPickingNothing(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 4))
	w.prose = true
	r := w.config(t, w.topic("ai-safety", "cs.LG", `max_per_day = 2
screening = "llm"`))

	err := r.refresh(t, morning)

	if err == nil || !strings.Contains(err.Error(), "ai-safety") {
		t.Errorf("refresh error = %v, want the topic to fail", err)
	}
	if len(w.ratedTitles()) != 0 {
		t.Errorf("rated %v after a broken screening reply", w.ratedTitles())
	}
}

func TestAnEmptyScreeningChoicePublishesNothingWithoutFailing(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 4))
	w.pick = func([]string, int) []int { return []int{} }
	r := w.config(t, w.topic("ai-safety", "cs.LG", `max_per_day = 2
screening = "llm"`))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	if len(w.ratedTitles()) != 0 || len(r.index(t).Topics[0].Days) != 0 {
		t.Errorf("rated %v, index %+v", w.ratedTitles(), r.index(t))
	}
}

func TestTheLiveIndexMatchesItsDayFilesWhileARefreshRuns(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	w.set("cs.LG", recent(1, 3))
	w.set("cs.CL", recent(10, 3))
	var mu sync.Mutex
	var broken []error
	w.during = func() {
		if err := catalog.Validate(os.DirFS(r.public)); err != nil {
			mu.Lock()
			broken = append(broken, err)
			mu.Unlock()
		}
	}
	if err := r.refresh(t, morning.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}

	if len(broken) > 0 {
		t.Errorf("mid-refresh, the live catalog failed the contract:\n%v", errors.Join(broken...))
	}
	if days := r.index(t).Topics; days[0].Days[0].Count != 3 || days[1].Days[0].Count != 3 {
		t.Errorf("index = %+v, want both topics' new papers", days)
	}
}

func TestARefreshNeverLeavesTheLiveIndexNamingBytesItDoesNotServe(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	// The index's directory refuses writes and the day file's does not, as when a run dies
	// between writing a day file and writing the index that lists it.
	live, err := filepath.EvalSymlinks(filepath.Join(r.public, "v1"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(live, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(live, 0o755) })

	w.set("cs.LG", recent(1, 3))
	r.refresh(t, morning.Add(time.Hour))

	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatalf("the live catalog fails the contract:\n%v", err)
	}
}

func TestAnUnreadableDayFailsOnlyItsTopicAndLeavesTheIndex(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.public, "v1", "topics", "ai-safety", "2026-11-29.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	w.set("cs.CL", recent(10, 3))
	err := r.refresh(t, morning.AddDate(0, 0, 1))

	if err == nil || !strings.Contains(err.Error(), "ai-safety") || strings.Contains(err.Error(), "ml-systems") {
		t.Errorf("refresh error = %v, want one naming only ai-safety", err)
	}
	idx := r.index(t)
	if len(idx.Topics[0].Days) != 0 {
		t.Errorf("ai-safety days = %+v, want the day whose bytes no longer match left out", idx.Topics[0].Days)
	}
	if len(idx.Topics[1].Days) != 2 {
		t.Errorf("ml-systems days = %+v, want its new day published", idx.Topics[1].Days)
	}
	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatal(err)
	}
}

func TestARetiredTopicsFilesGoADayAfterItLeavesTheIndex(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	dir := t.TempDir()
	both := w.configIn(t, dir, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	if err := both.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	one := w.configIn(t, dir, w.topic("ml-systems", "cs.CL", ""))

	if err := one.refresh(t, morning.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if idx := one.index(t); len(idx.Topics) != 1 || len(one.dates(t, "ai-safety")) != 1 {
		t.Errorf("index = %+v, ai-safety files = %v; want it unlisted but still on disk", idx, one.dates(t, "ai-safety"))
	}

	if err := one.refresh(t, morning.Add(25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		filepath.Join(one.public, "v1", "topics", "ai-safety"),
		filepath.Join(one.state, "topics", "ai-safety.json"),
		filepath.Join(one.state, "topics", "ai-safety.requests.json"),
	} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is still there (%v)", path, err)
		}
	}
	if got := one.dates(t, "ml-systems"); !slices.Equal(got, []string{"2026-11-29"}) {
		t.Errorf("ml-systems day files = %v, want its one day kept", got)
	}
}

func TestAnOpenAlexPaperWithAnInvalidURLStillLetsEveryTopicPublish(t *testing.T) {
	w := newWorld(t)
	w.set("cs.CL", recent(10, 2))
	openalex := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		io.WriteString(rw, `{"meta": {"next_cursor": null}, "results": [{"id": "https://openalex.org/W7", "title": "Paper 7",
			"doi": "doi:10.1234/w7", "publication_date": "2026-11-27",
			"best_oa_location": {"landing_page_url": "journal.example/w7", "pdf_url": "ftp://journal.example/w7.pdf"}}]}`)
	}))
	t.Cleanup(openalex.Close)
	r := w.config(t, fmt.Sprintf(`
[[topics]]
id = "ai-safety"
name = "AI safety"
description = "Papers about AI safety."
screening = "none"
[[topics.sources]]
type = "openalex"
search = "safety"
base_url = %q
`, openalex.URL), w.topic("ml-systems", "cs.CL", ""))

	if err := r.refresh(t, morning); err != nil {
		t.Fatal(err)
	}

	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatalf("output fails the contract:\n%v", err)
	}
	papers := r.day(t, "ai-safety", "2026-11-29").Papers
	if len(papers) != 1 || papers[0].URL != "https://openalex.org/W7" || papers[0].PDFURL != nil {
		t.Errorf("ai-safety papers = %+v, want W7 with its OpenAlex page and no PDF", papers)
	}
	if got := len(r.day(t, "ml-systems", "2026-11-29").Papers); got != 2 {
		t.Errorf("ml-systems published %d papers, want 2", got)
	}
}

// legacyPaper is a rated paper as a server before this one may have published it.
func legacyPaper(id, url string) catalog.Paper {
	return catalog.Paper{
		ID: "arxiv:" + id, Source: "arxiv", Title: "Legacy " + id, Abstract: "", Authors: []string{}, Categories: []string{},
		Published: "2026-11-20", URL: url, Importance: 5, Tags: []string{"safety"}, Why: "It matters.", Signals: map[string]float64{},
	}
}

func TestALiveDayThatFailsTheContractIsLeftOutAndEveryOtherTopicPublishes(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	r := w.config(t, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	// A plain v1 directory from before generations, whose newer day decodes but has an FTP url.
	entry := catalog.IndexTopic{ID: "ai-safety", Name: "Topic ai-safety", Description: "Papers about ai-safety."}
	for date, p := range map[string]catalog.Paper{
		"2026-11-28": legacyPaper("2610.00002", "ftp://arxiv.org/abs/2610.00002"),
		"2026-11-27": legacyPaper("2610.00001", "https://arxiv.org/abs/2610.00001"),
	} {
		day := catalog.Day{Schema: catalog.Schema, Topic: "ai-safety", Date: date, Papers: []catalog.Paper{p}}
		raw, err := catalog.Encode(day)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(r.public, "v1", filepath.FromSlash(catalog.DayPath("ai-safety", date)))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		entry.Days = append(entry.Days, catalog.Ref("ai-safety", date, day, raw))
	}
	slices.SortFunc(entry.Days, func(a, b catalog.DayRef) int { return strings.Compare(b.Date, a.Date) })
	index, err := catalog.Encode(catalog.Index{Schema: catalog.Schema, GeneratedAt: "2026-11-28T06:00:00Z", Name: "Test Feed", Topics: []catalog.IndexTopic{entry}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(r.public, "v1", "index.json"), index, 0o644); err != nil {
		t.Fatal(err)
	}

	var log strings.Builder
	err = r.refreshWith(t, func() time.Time { return morning }, &log)

	if err == nil || !strings.Contains(err.Error(), "ai-safety") || strings.Contains(err.Error(), "ml-systems") {
		t.Errorf("refresh error = %v, want one naming only ai-safety", err)
	}
	if !strings.Contains(log.String(), `msg="leaving out a live day that fails the contract" topic=ai-safety date=2026-11-28`) {
		t.Errorf("log = %s\nwant a warning naming ai-safety's day 2026-11-28", log.String())
	}
	idx := r.index(t)
	if days := idx.Topics[0].Days; len(days) != 1 || days[0].Date != "2026-11-27" {
		t.Errorf("ai-safety days = %+v, want only the valid 2026-11-27", days)
	}
	if got := len(r.day(t, "ml-systems", "2026-11-29").Papers); got != 2 {
		t.Errorf("ml-systems published %d papers, want 2", got)
	}
	if err := catalog.Validate(os.DirFS(r.public)); err != nil {
		t.Fatal(err)
	}

	if err := r.refresh(t, morning.Add(time.Hour)); err != nil {
		t.Errorf("the next refresh = %v, want ai-safety healthy again", err)
	}
	if got := len(r.day(t, "ai-safety", "2026-11-29").Papers); got != 2 {
		t.Errorf("ai-safety published %d papers once its bad day was out, want 2", got)
	}
}

func TestADaysGraceRunsFromTheSwitchNotTheStartOfASlowRefresh(t *testing.T) {
	w := newWorld(t)
	w.set("cs.LG", recent(1, 2))
	w.set("cs.CL", recent(10, 2))
	dir := t.TempDir()
	both := w.configIn(t, dir, w.topic("ai-safety", "cs.LG", ""), w.topic("ml-systems", "cs.CL", ""))
	if err := both.refresh(t, morning); err != nil {
		t.Fatal(err)
	}
	one := w.configIn(t, dir, w.topic("ml-systems", "cs.CL", ""))
	w.set("cs.CL", recent(10, 3))

	// The refresh that drops ai-safety starts an hour later and takes two hours, the time its LLM
	// request takes.
	start := morning.Add(time.Hour)
	switched := start.Add(2 * time.Hour)
	var slow atomic.Bool
	w.during = func() { slow.Store(true) }
	clock := func() time.Time {
		if slow.Load() {
			return switched
		}
		return start
	}
	if err := one.refreshWith(t, clock, io.Discard); err != nil {
		t.Fatal(err)
	}
	if !slow.Load() {
		t.Fatal("the refresh sent no LLM request, so its clock never moved")
	}

	if err := one.refresh(t, switched.Add(catalog.Grace-6*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := one.dates(t, "ai-safety"); !slices.Equal(got, []string{"2026-11-29"}) {
		t.Errorf("ai-safety day files 23.9 hours after it left the index = %v, want its day still served", got)
	}
}

// published holds catalogs exactly as earlier releases wrote them, one folder per snapshot. Add
// one whenever the example catalog's format changes.
const published = "../../../docs/examples/published"

// An upgraded server finds day files an earlier release wrote, and carries them forward. A change
// within schema 1 must keep them published, also when a topic fails and keeps its live days.
func TestAnUpgradedServerKeepsPublishingTheDaysAnEarlierReleaseWrote(t *testing.T) {
	snapshots, err := os.ReadDir(published)
	if err != nil || len(snapshots) == 0 {
		t.Fatalf("no published snapshots: %v", err)
	}
	// An earlier release left either its live generation or, before generations, a plain v1/.
	layouts := map[string]func(t *testing.T, public string, old fs.FS){
		"generation": func(t *testing.T, public string, old fs.FS) {
			if err := os.CopyFS(filepath.Join(public, ".generations", "1", "v1"), mustSub(t, old, "v1")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(".generations/1/v1", filepath.Join(public, "v1")); err != nil {
				t.Fatal(err)
			}
		},
		"plain": func(t *testing.T, public string, old fs.FS) {
			if err := os.CopyFS(filepath.Join(public, "v1"), mustSub(t, old, "v1")); err != nil {
				t.Fatal(err)
			}
		},
	}
	for _, s := range snapshots {
		for layout, install := range layouts {
			t.Run(s.Name()+"/"+layout, func(t *testing.T) {
				old := os.DirFS(filepath.Join(published, s.Name()))
				var want catalog.Index
				raw, err := fs.ReadFile(old, "v1/index.json")
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(raw, &want); err != nil {
					t.Fatal(err)
				}

				if len(want.Topics) < 2 {
					t.Fatal("the snapshot needs a topic that fails and one that publishes")
				}
				w := newWorld(t)
				var topics []string
				fresh := map[string][]entry{}
				for i, topic := range want.Topics {
					cat := "cs.T" + string(rune('A'+i)) // the mock reads letters only
					w.down[cat] = i == 0                // the first topic fails and keeps its live days
					fresh[topic.ID] = recent(100*(i+1), 2)
					w.set(cat, fresh[topic.ID])
					topics = append(topics, w.topic(topic.ID, cat, ""))
				}
				r := w.config(t, topics...)
				if err := os.MkdirAll(r.public, 0o755); err != nil {
					t.Fatal(err)
				}
				install(t, r.public, old)
				day, err := time.Parse(time.DateOnly, want.Topics[0].Days[0].Date)
				if err != nil {
					t.Fatal(err)
				}

				failed := want.Topics[0].ID
				if err := r.refresh(t, day.Add(6*time.Hour)); err == nil || !strings.Contains(err.Error(), "topic "+failed) {
					t.Fatalf("refresh = %v, want topic %s's injected failure", err, failed)
				}

				if err := catalog.Validate(os.DirFS(r.public)); err != nil {
					t.Fatalf("catalog after upgrade: %v", err)
				}
				got := r.index(t)
				for _, topic := range want.Topics {
					for _, d := range topic.Days {
						var oldDay catalog.Day
						raw, err := fs.ReadFile(old, "v1/"+d.Path)
						if err != nil {
							t.Fatal(err)
						}
						if err := json.Unmarshal(raw, &oldDay); err != nil {
							t.Fatal(err)
						}
						if !listed(got, topic.ID, d.Date) {
							t.Fatalf("%s %s left the index after the upgrade", topic.ID, d.Date)
						}
						kept := ids(r.day(t, topic.ID, d.Date).Papers)
						for _, id := range ids(oldDay.Papers) {
							if !slices.Contains(kept, id) {
								t.Errorf("%s %s lost %s after the upgrade", topic.ID, d.Date, id)
							}
						}
					}
					// A healthy topic shows the refresh published a new generation.
					if topic.ID == failed {
						continue
					}
					today := ids(r.day(t, topic.ID, day.Format(time.DateOnly)).Papers)
					for _, e := range fresh[topic.ID] {
						if !slices.Contains(today, "arxiv:"+e.id) {
							t.Errorf("%s did not publish its new paper %s", topic.ID, e.id)
						}
					}
				}
			})
		}
	}
}

func listed(idx catalog.Index, topic, date string) bool {
	for _, t := range idx.Topics {
		if t.ID == topic {
			for _, d := range t.Days {
				if d.Date == date {
					return true
				}
			}
		}
	}
	return false
}

func mustSub(t *testing.T, fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		t.Fatal(err)
	}
	return sub
}
