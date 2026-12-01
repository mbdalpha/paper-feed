package sources

import (
	"context"
	"encoding/json"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
)

// fetchHuggingFace returns the latest Hugging Face daily papers. They are arXiv papers, so they get
// arXiv ids and merge with the same paper from an arxiv source, adding its upvotes as a signal.
func fetchHuggingFace(ctx context.Context, env *Env, s Spec) ([]catalog.Candidate, error) {
	body, err := env.HTTP.Get(ctx, sourcePolicy, s.BaseURL+"/daily_papers", nil)
	if err != nil {
		return nil, err
	}
	return parseHuggingFace(body, env.Today)
}

func parseHuggingFace(body []byte, today time.Time) ([]catalog.Candidate, error) {
	var items []struct {
		Paper struct {
			ID          string `json:"id"`
			Title       string `json:"title"`
			Summary     string `json:"summary"`
			PublishedAt string `json:"publishedAt"`
			Upvotes     int    `json:"upvotes"`
			Authors     []struct {
				Name string `json:"name"`
			} `json:"authors"`
		} `json:"paper"`
	}
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, err
	}
	var out []catalog.Candidate
	for _, item := range items {
		p := item.Paper
		id := arxivVersion.ReplaceAllString(p.ID, "")
		title := catalog.Collapse(p.Title)
		if id == "" || title == "" {
			continue
		}
		published := day(today)
		if t, err := time.Parse(time.RFC3339, p.PublishedAt); err == nil {
			published = day(t)
		}
		var authors []string
		for _, a := range p.Authors {
			if name := catalog.Collapse(a.Name); name != "" {
				authors = append(authors, name)
			}
		}
		c := arxivPaper(id, title, catalog.Collapse(p.Summary), authors, nil, published)
		c.Signals = map[string]float64{"hfUpvotes": float64(p.Upvotes)}
		out = append(out, c)
	}
	return out, nil
}
