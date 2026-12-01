package sources

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
)

const (
	arxivPageSize   = 300
	arxivMaxResults = 2400
	// arXiv asks API clients to wait 3 seconds between requests.
	arxivGap = 3 * time.Second
)

var (
	arxivPolicy  = httpx.Policy{Attempts: 4, BaseDelay: 5 * time.Second, RequestTimeout: 90 * time.Second, MaxWait: time.Minute}
	arxivVersion = regexp.MustCompile(`v\d+$`)
)

// fetchArxiv pages through the papers submitted within the lookback window, newest first. arXiv
// filters by submittedDate itself, so a page never holds papers outside the window.
func fetchArxiv(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error) {
	since := env.Today.AddDate(0, 0, -s.LookbackDays)
	var out []catalog.Candidate
	for start := 0; ; start += arxivPageSize {
		body, err := env.get(ctx, &env.arxiv, arxivGap, arxivPolicy, httpx.Request{URL: arxivURL(s, since, env.Today, start)})
		if err != nil {
			return out, fmt.Errorf("page at %d: %w", start, err)
		}
		total, papers, err := parseArxiv(body)
		if err != nil {
			return out, fmt.Errorf("page at %d: %w", start, err)
		}
		out = append(out, papers...)
		next := start + arxivPageSize
		if len(papers) == 0 || next >= total {
			return out, nil
		}
		if next >= arxivMaxResults {
			env.Log.Info("arxiv listed more papers than one run reads", "total", total, "read", next)
			return out, nil
		}
	}
}

func arxivURL(s Spec, since, until time.Time, start int) string {
	var terms []string
	if len(s.Categories) > 0 {
		terms = append(terms, "(cat:"+strings.Join(s.Categories, " OR cat:")+")")
	}
	if s.Query != "" {
		terms = append(terms, "("+s.Query+")")
	}
	terms = append(terms, "submittedDate:["+since.Format("20060102")+"0000 TO "+until.Format("20060102")+"2359]")
	q := url.Values{
		"search_query": {strings.Join(terms, " AND ")},
		"sortBy":       {"submittedDate"},
		"sortOrder":    {"descending"},
		"start":        {strconv.Itoa(start)},
		"max_results":  {strconv.Itoa(arxivPageSize)},
	}
	return s.BaseURL + "/query?" + q.Encode()
}

// atomFeed matches elements by local name, which is unambiguous in arXiv's feed.
type atomFeed struct {
	Total   int `xml:"totalResults"`
	Entries []struct {
		ID         string   `xml:"id"`
		Published  string   `xml:"published"`
		Title      string   `xml:"title"`
		Summary    string   `xml:"summary"`
		Authors    []string `xml:"author>name"`
		Categories []struct {
			Term string `xml:"term,attr"`
		} `xml:"category"`
	} `xml:"entry"`
}

// parseArxiv reads one page of the Atom feed and the total number of matches.
func parseArxiv(body []byte) (int, []catalog.Candidate, error) {
	var feed atomFeed
	if err := xml.Unmarshal(body, &feed); err != nil {
		return 0, nil, err
	}
	var out []catalog.Candidate
	for _, e := range feed.Entries {
		_, id, ok := strings.Cut(strings.TrimSpace(e.ID), "/abs/")
		published, err := time.Parse(time.RFC3339, strings.TrimSpace(e.Published))
		if !ok || err != nil {
			continue
		}
		id = arxivVersion.ReplaceAllString(id, "")
		var categories []string
		for _, c := range e.Categories {
			if c.Term != "" && !slices.Contains(categories, c.Term) {
				categories = append(categories, c.Term)
			}
		}
		var authors []string
		for _, a := range e.Authors {
			if a = catalog.Collapse(a); a != "" {
				authors = append(authors, a)
			}
		}
		out = append(out, arxivPaper(id, catalog.Collapse(e.Title), catalog.Collapse(e.Summary), authors, categories, day(published)))
	}
	total := feed.Total
	if total == 0 {
		total = len(out)
	}
	return total, out, nil
}

func arxivPaper(id, title, abstract string, authors, categories []string, published string) catalog.Candidate {
	return catalog.Candidate{
		ID: "arxiv:" + id, Source: "arxiv", Title: title, Abstract: abstract,
		Authors: authors, Categories: categories, Published: published,
		URL: "https://arxiv.org/abs/" + id, PDFURL: ptr("https://arxiv.org/pdf/" + id),
	}
}
