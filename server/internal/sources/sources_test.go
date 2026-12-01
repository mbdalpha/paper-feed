package sources

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
)

var today = time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)

// testEnv records every wait instead of sleeping.
func testEnv() (*Env, *[]time.Duration) {
	var mu sync.Mutex
	var waits []time.Duration
	c := httpx.New("test")
	c.Now = func() time.Time { return today.Add(6 * time.Hour) }
	c.Sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
	return NewEnv(c, today, slog.New(slog.NewTextHandler(io.Discard, nil)), DefaultPacing), &waits
}

func spec(t *testing.T, s Spec) Spec {
	t.Helper()
	if err := s.Normalize(); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestParsesArxivAtomEntries(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns="http://www.w3.org/2005/Atom" xmlns:arxiv="http://arxiv.org/schemas/atom" xmlns:opensearch="http://a9.com/-/spec/opensearch/1.1/">
  <title>arXiv Query</title>
  <opensearch:totalResults>1434</opensearch:totalResults>
  <entry>
    <id>http://arxiv.org/abs/2611.30494v2</id>
    <published>2026-11-25T18:59:58Z</published>
    <title>When Can LLMs
      Engineer Their Own Context?</title>
    <summary>  We benchmark
      context engineering. </summary>
    <author><name>Ada Lovelace</name><arxiv:affiliation>Lab</arxiv:affiliation></author>
    <author><name>Alan Turing</name></author>
    <arxiv:primary_category term="cs.CL"/>
    <category term="cs.CL"/>
    <category term="cs.LG"/>
    <category term="cs.CL"/>
  </entry>
</feed>`

	total, papers, err := parseArxiv([]byte(xml))

	if err != nil || total != 1434 || len(papers) != 1 {
		t.Fatalf("total %d, papers %v, err %v", total, papers, err)
	}
	want := catalog.Candidate{
		ID: "arxiv:2611.30494", Source: "arxiv", Title: "When Can LLMs Engineer Their Own Context?",
		Abstract: "We benchmark context engineering.", Authors: []string{"Ada Lovelace", "Alan Turing"},
		Categories: []string{"cs.CL", "cs.LG"}, Published: "2026-11-25",
		URL: "https://arxiv.org/abs/2611.30494", PDFURL: ptr("https://arxiv.org/pdf/2611.30494"),
	}
	if !reflect.DeepEqual(papers[0], want) {
		t.Errorf("got  %+v\nwant %+v", papers[0], want)
	}
}

func TestAsksArxivForTheCategoriesAndQueryWithinTheSubmissionWindow(t *testing.T) {
	s := spec(t, Spec{Type: "arxiv", Categories: []string{"cs.LG", "cs.CL"}, Query: `abs:"language model"`})

	u, err := url.Parse(arxivURL(s, today.AddDate(0, 0, -5), today, 300))

	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	if want := `(cat:cs.LG OR cat:cs.CL) AND (abs:"language model") AND submittedDate:[202611230000 TO 202611282359]`; q.Get("search_query") != want {
		t.Errorf("search_query = %q, want %q", q.Get("search_query"), want)
	}
	if u.Host != "export.arxiv.org" || q.Get("start") != "300" || q.Get("max_results") != "300" || q.Get("sortBy") != "submittedDate" {
		t.Errorf("url = %s", u)
	}
}

// arxivPages serves total entries in pages, and fails the page at failAt if it is not -1.
func arxivPages(t *testing.T, total, failAt int) (*httptest.Server, *[]int) {
	var starts []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _ := strconv.Atoi(r.URL.Query().Get("start"))
		starts = append(starts, start)
		if start == failAt {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `<feed xmlns="http://www.w3.org/2005/Atom"><totalResults>%d</totalResults>`, total)
		for i := start; i < min(start+arxivPageSize, total); i++ {
			fmt.Fprintf(w, `<entry><id>http://arxiv.org/abs/2611.%05dv1</id><published>2026-11-27T00:00:00Z</published><title>T%d</title></entry>`, i, i)
		}
		io.WriteString(w, `</feed>`)
	}))
	t.Cleanup(srv.Close)
	return srv, &starts
}

func TestPagesThroughArxivThreeSecondsApart(t *testing.T) {
	srv, starts := arxivPages(t, 700, -1)
	env, waits := testEnv()

	papers, err := Fetch(context.Background(), env, spec(t, Spec{Type: "arxiv", Categories: []string{"cs.LG"}, BaseURL: srv.URL}))

	if err != nil || len(papers) != 700 {
		t.Fatalf("got %d papers, err %v", len(papers), err)
	}
	if !reflect.DeepEqual(*starts, []int{0, 300, 600}) {
		t.Errorf("requested pages at %v", *starts)
	}
	if !reflect.DeepEqual(*waits, []time.Duration{3 * time.Second, 3 * time.Second}) {
		t.Errorf("waits = %v, want 3 s before each later page", *waits)
	}
}

func TestTheArxivGapHoldsAcrossTopics(t *testing.T) {
	srv, _ := arxivPages(t, 1, -1)
	env, waits := testEnv()
	s := spec(t, Spec{Type: "arxiv", Categories: []string{"cs.LG"}, BaseURL: srv.URL})

	for range 2 {
		if _, err := Fetch(context.Background(), env, s); err != nil {
			t.Fatal(err)
		}
	}

	if !reflect.DeepEqual(*waits, []time.Duration{3 * time.Second}) {
		t.Errorf("waits = %v, want one 3 s gap between the two topics' requests", *waits)
	}
}

func TestARetriedArxivPageWaitsOutTheGapToo(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 {
			http.Error(w, "busy", http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, `<feed xmlns="http://www.w3.org/2005/Atom"><totalResults>0</totalResults></feed>`)
	}))
	defer srv.Close()
	env, waits := testEnv()
	env.HTTP.Jitter = func(time.Duration) time.Duration { return 0 }

	if _, err := Fetch(context.Background(), env, spec(t, Spec{Type: "arxiv", Categories: []string{"cs.LG"}, BaseURL: srv.URL})); err != nil {
		t.Fatal(err)
	}

	// The backoff is half of arxivPolicy's 5 s base. The clock stands still, so the gate then waits
	// the full gap before the retry.
	if want := []time.Duration{2500 * time.Millisecond, 3 * time.Second}; !reflect.DeepEqual(*waits, want) {
		t.Errorf("waits = %v, want %v", *waits, want)
	}
}

func TestPacesOpenAlexAndHoldsHeavyQueriesToOneASecond(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"meta": {}, "results": []}`)
	}))
	defer srv.Close()
	for _, c := range []struct {
		name string
		spec Spec
		want time.Duration
	}{
		{"a plain filter", Spec{Filter: "type:article"}, 200 * time.Millisecond},
		{"a search with six operators", Spec{Search: "a AND b OR c AND d OR e NOT f AND g"}, time.Second},
		{"eleven topics", Spec{Filter: "topics.id:T1|T2|T3|T4|T5|T6|T7|T8|T9|T10|T11"}, time.Second},
	} {
		env, waits := testEnv()
		env.pacing.OpenAlex = 200 * time.Millisecond
		c.spec.Type, c.spec.BaseURL = "openalex", srv.URL
		s := spec(t, c.spec)

		for range 2 {
			if _, err := Fetch(context.Background(), env, s); err != nil {
				t.Fatal(err)
			}
		}

		if !reflect.DeepEqual(*waits, []time.Duration{c.want}) {
			t.Errorf("%s: waits = %v, want one of %v", c.name, *waits, c.want)
		}
	}
}

func TestAFailedLaterArxivPageKeepsTheEarlierPages(t *testing.T) {
	srv, _ := arxivPages(t, 700, 300)
	env, _ := testEnv()

	papers, err := Fetch(context.Background(), env, spec(t, Spec{Type: "arxiv", Categories: []string{"cs.LG"}, BaseURL: srv.URL}))

	if err == nil || len(papers) != 300 {
		t.Errorf("got %d papers and err %v, want the first page and an error", len(papers), err)
	}
}

func TestParsesHuggingFaceDailyPapersAsArxivPapersWithUpvotes(t *testing.T) {
	body := `[{"paper": {"id": "2611.33885", "title": "Box\nLatents", "summary": "s", "upvotes": 17,
        "publishedAt": "2026-11-25T00:00:00.000Z", "authors": [{"_id": "x", "name": "Yankuan Chi", "hidden": false}]},
        "numComments": 2}]`

	papers, err := parseHuggingFace([]byte(body), today)

	if err != nil || len(papers) != 1 {
		t.Fatalf("papers %v, err %v", papers, err)
	}
	p := papers[0]
	if p.ID != "arxiv:2611.33885" || p.Source != "arxiv" || p.Title != "Box Latents" || p.Published != "2026-11-25" ||
		p.Signals["hfUpvotes"] != 17 || !reflect.DeepEqual(p.Authors, []string{"Yankuan Chi"}) {
		t.Errorf("got %+v", p)
	}
}

func TestFetchesFirstVersionsFromBiorxivPageByPage(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		cursor := strings.TrimPrefix(r.URL.Path, "/details/biorxiv/2026-11-23/2026-11-28/")
		if cursor == "0" {
			io.WriteString(w, `{"messages": [{"status": "ok", "cursor": 0, "count": 2, "total": "3"}], "collection": [
                {"doi": "10.1101/2026.11.20.1", "title": "Sleep <i>spindles</i>", "authors": "Festa, D.; Gjorgjieva, J.;",
                 "date": "2026-11-24", "version": "1", "category": "neuroscience", "abstract": "<p>One.</p><p>Two.</p>"},
                {"doi": "10.1101/2024.10.12.2", "title": "Old preprint, new version", "authors": "A, B.",
                 "date": "2026-11-25", "version": "6", "category": "neuroscience", "abstract": "x"}]}`)
			return
		}
		io.WriteString(w, `{"messages": [{"status": "ok", "cursor": "2", "count": 1, "total": "3"}], "collection": [
            {"doi": "10.64898/2026.11.24.3", "title": "Grid cells", "authors": "", "date": "2026-11-26", "version": "1", "category": "neuroscience", "abstract": ""}]}`)
	}))
	defer srv.Close()
	env, _ := testEnv()

	papers, err := Fetch(context.Background(), env, spec(t, Spec{Type: "biorxiv", Categories: []string{"Neuroscience"}, BaseURL: srv.URL}))

	if err != nil || len(papers) != 2 {
		t.Fatalf("papers %+v, err %v", papers, err)
	}
	want := catalog.Candidate{
		ID: "biorxiv:10.1101/2026.11.20.1", Source: "biorxiv", Title: "Sleep spindles", Abstract: "One. Two.",
		Authors: []string{"Festa, D.", "Gjorgjieva, J."}, Categories: []string{"neuroscience"}, Published: "2026-11-24",
		URL:    "https://www.biorxiv.org/content/10.1101/2026.11.20.1v1",
		PDFURL: ptr("https://www.biorxiv.org/content/10.1101/2026.11.20.1v1.full.pdf"),
	}
	if !reflect.DeepEqual(papers[0], want) {
		t.Errorf("got  %+v\nwant %+v", papers[0], want)
	}
	if papers[1].ID != "biorxiv:10.64898/2026.11.24.3" {
		t.Errorf("second page gave %+v", papers[1])
	}
	if want := []string{"/details/biorxiv/2026-11-23/2026-11-28/0?category=neuroscience", "/details/biorxiv/2026-11-23/2026-11-28/2?category=neuroscience"}; !reflect.DeepEqual(paths, want) {
		t.Errorf("requests = %v, want %v", paths, want)
	}
}

func TestQueriesOpenAlexForRecentOpenAccessWorksWithoutInventingAMailto(t *testing.T) {
	var query url.Values
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query, auth = r.URL.Query(), r.Header.Get("Authorization")
		io.WriteString(w, `{"meta": {"next_cursor": null}, "results": [
            {"id": "https://openalex.org/W1", "doi": "https://doi.org/10.1/x", "title": "A <i>new</i> channel",
             "publication_date": "2026-11-20", "abstract_inverted_index": {"Light": [0], "gates": [1, 3], "it": [2]},
             "authorships": [{"author": {"display_name": "Elena Govorunova"}}],
             "best_oa_location": {"pdf_url": null, "landing_page_url": "https://doi.org/10.1/x"},
             "topics": [{"display_name": "Optogenetics"}]},
            {"id": "https://openalex.org/W2", "doi": null, "title": "With a PDF", "publication_date": "2026-11-21",
             "primary_location": {"landing_page_url": "https://journal.example/w2"},
             "best_oa_location": {"pdf_url": "https://journal.example/w2.pdf"}}]}`)
	}))
	defer srv.Close()
	env, _ := testEnv()

	papers, err := Fetch(context.Background(), env, spec(t, Spec{Type: "openalex", Search: "channelrhodopsin", Filter: "type:article", BaseURL: srv.URL}))

	if err != nil || len(papers) != 2 {
		t.Fatalf("papers %+v, err %v", papers, err)
	}
	if got, want := query.Get("filter"), "from_publication_date:2026-11-23,to_publication_date:2026-11-28,is_oa:true,type:article"; got != want {
		t.Errorf("filter = %q, want %q", got, want)
	}
	if query.Get("search") != "channelrhodopsin" || query.Has("mailto") || query.Has("cursor") || auth != "" {
		t.Errorf("query %v, authorization %q", query, auth)
	}
	want := catalog.Candidate{
		ID: "openalex:W1", Source: "openalex", Title: "A new channel", Abstract: "Light gates it gates",
		Authors: []string{"Elena Govorunova"}, Categories: []string{"Optogenetics"}, Published: "2026-11-20",
		URL: "https://doi.org/10.1/x",
	}
	if !reflect.DeepEqual(papers[0], want) {
		t.Errorf("got  %+v\nwant %+v", papers[0], want)
	}
	if p := papers[1]; p.URL != "https://journal.example/w2" || p.PDFURL == nil || *p.PDFURL != "https://journal.example/w2.pdf" {
		t.Errorf("got %+v", p)
	}
}

func TestOpenAlexGivesArxivPreprintsTheirArxivIDs(t *testing.T) {
	body := `{"meta": {}, "results": [
        {"id": "https://openalex.org/W3", "doi": "https://doi.org/10.48550/arxiv.2611.01234", "title": "By DOI", "publication_date": "2026-11-20"},
        {"id": "https://openalex.org/W4", "doi": "https://doi.org/10.1/journal", "title": "By location", "publication_date": "2026-11-20",
         "locations": [{"landing_page_url": "https://doi.org/10.1/journal"}, {"landing_page_url": "http://arxiv.org/abs/2611.05678v2", "pdf_url": "https://arxiv.org/pdf/2611.05678v2"}]},
        {"id": "https://openalex.org/W5", "doi": "https://doi.org/10.48550/arxiv.hep-th/9901001", "title": "Old style", "publication_date": "2026-11-20"},
        {"id": "https://openalex.org/W6", "doi": null, "title": "An arXiv listing page", "publication_date": "2026-11-20",
         "primary_location": {"landing_page_url": "https://arxiv.org/list/cs.LG/recent"}}]}`

	_, papers, err := parseOpenAlex([]byte(body))

	if err != nil || len(papers) != 4 {
		t.Fatalf("papers %+v, err %v", papers, err)
	}
	want := []struct{ id, source, url string }{
		{"arxiv:2611.01234", "arxiv", "https://arxiv.org/abs/2611.01234"},
		{"arxiv:2611.05678", "arxiv", "https://arxiv.org/abs/2611.05678"},
		{"arxiv:hep-th/9901001", "arxiv", "https://arxiv.org/abs/hep-th/9901001"},
		{"openalex:W6", "openalex", "https://arxiv.org/list/cs.LG/recent"},
	}
	for i, w := range want {
		if p := papers[i]; p.ID != w.id || p.Source != w.source || p.URL != w.url {
			t.Errorf("paper %d = %s from %s at %s, want %s from %s at %s", i, p.ID, p.Source, p.URL, w.id, w.source, w.url)
		}
	}
}

func TestOpenAlexSendsTheOwnersMailtoAndKeyAndPagesWithACursor(t *testing.T) {
	var queries []url.Values
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries, auth = append(queries, r.URL.Query()), r.Header.Get("Authorization")
		if r.URL.Query().Get("cursor") == "*" {
			io.WriteString(w, `{"meta": {"next_cursor": "c2"}, "results": [{"id": "https://openalex.org/W1", "title": "One", "publication_date": "2026-11-20"}]}`)
			return
		}
		io.WriteString(w, `{"meta": {"next_cursor": null}, "results": [{"id": "https://openalex.org/W2", "title": "Two", "publication_date": "2026-11-20"}]}`)
	}))
	defer srv.Close()
	keyPath := filepath.Join(t.TempDir(), "openalex")
	os.WriteFile(keyPath, []byte("oa-key\n"), 0o600)
	env, _ := testEnv()
	open := false

	papers, err := Fetch(context.Background(), env, spec(t, Spec{
		Type: "openalex", Filter: "type:article", OpenAccess: &open, Mailto: "owner@example.org", APIKeyFile: keyPath, BaseURL: srv.URL,
	}))

	if err != nil || len(papers) != 2 || len(queries) != 2 {
		t.Fatalf("papers %+v, %d requests, err %v", papers, len(queries), err)
	}
	if auth != "Bearer oa-key" || queries[0].Get("mailto") != "owner@example.org" || queries[1].Get("cursor") != "c2" ||
		strings.Contains(queries[0].Get("filter"), "is_oa") {
		t.Errorf("queries %v, authorization %q", queries, auth)
	}
}

func TestSpecsRejectFieldsTheirTypeDoesNotRead(t *testing.T) {
	for name, s := range map[string]Spec{
		"unknown type":          {Type: "pubmed"},
		"arxiv with search":     {Type: "arxiv", Categories: []string{"cs.LG"}, Search: "x"},
		"arxiv with nothing":    {Type: "arxiv"},
		"openalex with nothing": {Type: "openalex"},
		"hf with lookback":      {Type: "huggingface-daily", LookbackDays: 3},
		"negative lookback":     {Type: "biorxiv", LookbackDays: -1},
	} {
		if err := s.Normalize(); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	s := spec(t, Spec{Type: "medrxiv", BaseURL: "http://mock/"})
	if s.LookbackDays != defaultLookbackDays || s.BaseURL != "http://mock" {
		t.Errorf("normalized to %+v", s)
	}
}
