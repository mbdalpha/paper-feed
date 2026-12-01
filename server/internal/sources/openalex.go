package sources

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/secret"
)

const (
	openAlexPerPage = 100
	// Without an API key OpenAlex serves only the first page of a query.
	openAlexMaxPages = 5
	openAlexFields   = "id,doi,title,display_name,publication_date,authorships,abstract_inverted_index,primary_location,best_oa_location,locations,topics"
	// OpenAlex takes at most one heavy query a second, with no bursts: a search with more than 5
	// AND/OR/NOT operators, or a filter with more than 10 |-joined topic or concept ids.
	openAlexHeavyGap = time.Second
)

var (
	arxivDOI     = regexp.MustCompile(`(?i)^(?:https?://(?:dx\.)?doi\.org/)?10\.48550/arxiv\.(.+)$`)
	arxivURLPath = regexp.MustCompile(`^/(?:abs|pdf)/(.+?)(?:\.pdf)?$`)
	// arxivID matches new-style ids such as 2611.01234 and old-style ones such as hep-th/9901001.
	arxivID = regexp.MustCompile(`^(?:\d{4}\.\d{4,5}|[a-z]+(?:-[a-z]+)*/\d{7})$`)

	booleanOperator = regexp.MustCompile(`\b(?:AND|OR|NOT)\b`)
)

// fetchOpenAlex returns works published within the lookback window, newest first, open access
// unless the spec sets open_access = false. It sends mailto and the API key only when the owner
// configured them.
func fetchOpenAlex(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error) {
	filters := []string{"from_publication_date:" + day(env.Today.AddDate(0, 0, -s.LookbackDays)), "to_publication_date:" + day(env.Today)}
	if (s.OpenAccess == nil || *s.OpenAccess) && !strings.Contains(s.Filter, "is_oa:") {
		filters = append(filters, "is_oa:true")
	}
	if s.Filter != "" {
		filters = append(filters, s.Filter)
	}
	q := url.Values{
		"filter":   {strings.Join(filters, ",")},
		"sort":     {"publication_date:desc"},
		"per-page": {strconv.Itoa(openAlexPerPage)},
		"select":   {openAlexFields},
	}
	if s.Search != "" {
		q.Set("search", s.Search)
	}
	if s.Mailto != "" {
		q.Set("mailto", s.Mailto)
	}
	var header http.Header
	key := ""
	pages := 1
	if s.APIKeyFile != "" {
		var err error
		if key, err = secret.Read(s.APIKeyFile); err != nil {
			return nil, err
		}
		header = http.Header{"Authorization": {"Bearer " + key}}
		pages = openAlexMaxPages
		q.Set("cursor", "*")
	}
	gap := env.pacing.OpenAlex
	if heavyOpenAlexQuery(s) {
		gap = max(gap, openAlexHeavyGap)
	}
	var out []catalog.Candidate
	for range pages {
		body, err := env.get(ctx, &env.openalex, gap, sourcePolicy, httpx.Request{URL: s.BaseURL + "/works?" + q.Encode(), Header: header, Secret: key})
		if err != nil {
			return out, err
		}
		next, papers, err := parseOpenAlex(body)
		if err != nil {
			return out, err
		}
		out = append(out, papers...)
		if next == "" || len(papers) == 0 || q.Get("cursor") == "" {
			break
		}
		q.Set("cursor", next)
	}
	return out, nil
}

// heavyOpenAlexQuery reports whether OpenAlex holds the spec's query to its lower rate for heavy
// queries.
func heavyOpenAlexQuery(s Spec) bool {
	if len(booleanOperator.FindAllString(s.Search, -1)) > 5 {
		return true
	}
	for _, f := range strings.Split(s.Filter, ",") {
		key, values, _ := strings.Cut(f, ":")
		if (strings.Contains(key, "topic") || strings.Contains(key, "concept")) && strings.Count(values, "|") >= 10 {
			return true
		}
	}
	return false
}

type openAlexLocation struct {
	LandingPageURL string `json:"landing_page_url"`
	PDFURL         string `json:"pdf_url"`
}

type openAlexPage struct {
	Meta struct {
		NextCursor string `json:"next_cursor"`
	} `json:"meta"`
	Results []struct {
		ID              string           `json:"id"`
		DOI             string           `json:"doi"`
		Title           string           `json:"title"`
		DisplayName     string           `json:"display_name"`
		PublicationDate string           `json:"publication_date"`
		InvertedIndex   map[string][]int `json:"abstract_inverted_index"`
		Authorships     []struct {
			Author struct {
				DisplayName string `json:"display_name"`
			} `json:"author"`
		} `json:"authorships"`
		PrimaryLocation *openAlexLocation  `json:"primary_location"`
		BestOALocation  *openAlexLocation  `json:"best_oa_location"`
		Locations       []openAlexLocation `json:"locations"`
		Topics          []struct {
			DisplayName string `json:"display_name"`
		} `json:"topics"`
	} `json:"results"`
}

func parseOpenAlex(body []byte) (string, []catalog.Candidate, error) {
	var page openAlexPage
	if err := json.Unmarshal(body, &page); err != nil {
		return "", nil, err
	}
	var out []catalog.Candidate
	for _, w := range page.Results {
		id := strings.TrimPrefix(w.ID, "https://openalex.org/")
		title := plain(w.Title)
		if title == "" {
			title = plain(w.DisplayName)
		}
		if id == "" || title == "" || !validDay(w.PublicationDate) {
			continue
		}
		var authors, categories []string
		for _, a := range w.Authorships {
			if name := catalog.Collapse(a.Author.DisplayName); name != "" {
				authors = append(authors, name)
			}
		}
		for _, t := range w.Topics {
			if name := catalog.Collapse(t.DisplayName); name != "" {
				categories = append(categories, name)
			}
		}
		abstract := abstractText(w.InvertedIndex)
		locations := w.Locations
		for _, loc := range []*openAlexLocation{w.PrimaryLocation, w.BestOALocation} {
			if loc != nil {
				locations = append(locations, *loc)
			}
		}
		// A preprint on arXiv keeps its arXiv id, so it merges with the copy an arxiv source finds.
		if arxiv := openAlexArxivID(w.DOI, locations); arxiv != "" {
			c := arxivPaper(arxiv, title, abstract, authors, categories, w.PublicationDate)
			c.Work = id
			out = append(out, c)
			continue
		}
		landing := "https://openalex.org/" + id
		switch {
		case catalog.WebURL(w.DOI):
			landing = w.DOI
		case w.PrimaryLocation != nil && catalog.WebURL(w.PrimaryLocation.LandingPageURL):
			landing = w.PrimaryLocation.LandingPageURL
		}
		var pdf *string
		if w.BestOALocation != nil && w.BestOALocation.PDFURL != "" {
			pdf = ptr(w.BestOALocation.PDFURL)
		}
		out = append(out, catalog.Candidate{
			ID: "openalex:" + id, Source: "openalex", Title: title, Abstract: abstract,
			Authors: authors, Categories: categories, Published: w.PublicationDate, URL: landing, PDFURL: pdf,
		})
	}
	return page.Meta.NextCursor, out, nil
}

// openAlexArxivID returns the arXiv id, without a version, of a work whose DOI is an arXiv DOI or
// that has a location on arxiv.org, or "".
func openAlexArxivID(doi string, locations []openAlexLocation) string {
	var found []string
	if m := arxivDOI.FindStringSubmatch(doi); m != nil {
		found = append(found, m[1])
	}
	for _, loc := range locations {
		for _, raw := range []string{loc.LandingPageURL, loc.PDFURL} {
			u, err := url.Parse(raw)
			if err != nil || (u.Host != "arxiv.org" && !strings.HasSuffix(u.Host, ".arxiv.org")) {
				continue
			}
			if m := arxivURLPath.FindStringSubmatch(u.Path); m != nil {
				found = append(found, m[1])
			}
		}
	}
	for _, id := range found {
		if id = arxivVersion.ReplaceAllString(id, ""); arxivID.MatchString(id) {
			return id
		}
	}
	return ""
}

// abstractText rebuilds an abstract from OpenAlex's inverted index of word to positions.
func abstractText(index map[string][]int) string {
	n := 0
	for _, positions := range index {
		for _, p := range positions {
			n = max(n, p+1)
		}
	}
	if n > 20000 {
		return ""
	}
	words := make([]string, n)
	for word, positions := range index {
		for _, p := range positions {
			if p >= 0 {
				words[p] = word
			}
		}
	}
	return plain(strings.Join(words, " "))
}
