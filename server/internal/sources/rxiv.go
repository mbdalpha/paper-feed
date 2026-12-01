package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
)

const rxivMaxResults = 3000

var sourcePolicy = httpx.Policy{Attempts: 3, BaseDelay: 2 * time.Second, RequestTimeout: 60 * time.Second, MaxWait: time.Minute}

// fetchRxiv returns the first versions of preprints that server posted within the lookback window,
// through api.biorxiv.org, which serves both bioRxiv and medRxiv. Later versions of older
// preprints are left out, since they are not new papers.
func fetchRxiv(server string) fetchFunc {
	return func(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error) {
		interval := day(env.Today.AddDate(0, 0, -s.LookbackDays)) + "/" + day(env.Today)
		categories := s.Categories
		if len(categories) == 0 {
			categories = []string{""}
		}
		var out []catalog.Candidate
		for _, category := range categories {
			for cursor := 0; cursor < rxivMaxResults; {
				u := s.BaseURL + "/details/" + server + "/" + interval + "/" + strconv.Itoa(cursor)
				if category != "" {
					u += "?category=" + url.QueryEscape(strings.ReplaceAll(strings.ToLower(category), " ", "_"))
				}
				body, err := env.get(ctx, &env.rxiv, env.pacing.Rxiv, sourcePolicy, httpx.Request{URL: u})
				if err != nil {
					return out, err
				}
				count, total, papers, err := parseRxiv(server, body)
				if err != nil {
					return out, err
				}
				out = append(out, papers...)
				cursor += count
				if count == 0 || cursor >= total {
					break
				}
			}
		}
		return out, nil
	}
}

type rxivPage struct {
	Messages []struct {
		Status string  `json:"status"`
		Count  flexInt `json:"count"`
		Total  flexInt `json:"total"`
	} `json:"messages"`
	Collection []struct {
		DOI      string `json:"doi"`
		Title    string `json:"title"`
		Authors  string `json:"authors"`
		Date     string `json:"date"`
		Version  string `json:"version"`
		Category string `json:"category"`
		Abstract string `json:"abstract"`
	} `json:"collection"`
}

func parseRxiv(server string, body []byte) (count, total int, papers []catalog.Candidate, err error) {
	var page rxivPage
	if err := json.Unmarshal(body, &page); err != nil {
		return 0, 0, nil, err
	}
	if len(page.Messages) == 0 {
		return 0, 0, nil, fmt.Errorf("reply has no messages")
	}
	m := page.Messages[0]
	if m.Status != "ok" {
		// The API answers "no posts found" for an empty interval.
		return 0, 0, nil, nil
	}
	for _, p := range page.Collection {
		if p.Version != "1" || p.DOI == "" || plain(p.Title) == "" || !validDay(p.Date) {
			continue
		}
		var authors []string
		for _, a := range strings.Split(p.Authors, ";") {
			if a = catalog.Collapse(a); a != "" {
				authors = append(authors, a)
			}
		}
		var categories []string
		if c := catalog.Collapse(p.Category); c != "" {
			categories = []string{c}
		}
		landing := "https://www." + server + ".org/content/" + p.DOI + "v" + p.Version
		papers = append(papers, catalog.Candidate{
			ID: server + ":" + p.DOI, Source: server, Title: plain(p.Title), Abstract: plain(p.Abstract),
			Authors: authors, Categories: categories, Published: p.Date,
			URL: landing, PDFURL: ptr(landing + ".full.pdf"),
		})
	}
	return int(m.Count), int(m.Total), papers, nil
}

func validDay(s string) bool {
	t, err := time.Parse(time.DateOnly, s)
	return err == nil && day(t) == s
}
