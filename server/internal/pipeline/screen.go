package pipeline

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/config"
	"github.com/mbdalpha/paper-feed/server/internal/llm"
)

// maxScreened caps the titles one run sends to LLM screening, five requests' worth.
const maxScreened = 5 * screenBatchSize

// screen picks at most quota of the unpublished candidates to rate.
func screen(ctx context.Context, p asker, t config.Topic, fresh []catalog.Candidate, quota int, log *slog.Logger) ([]catalog.Candidate, error) {
	switch t.Screening {
	case config.ScreenKeywords:
		return byKeywords(fresh, t.Keywords, quota), nil
	case config.ScreenNone:
		sorted := slices.SortedStableFunc(slices.Values(fresh), newerFirst)
		return sorted[:min(quota, len(sorted))], nil
	}
	if len(fresh) <= quota {
		return fresh, nil
	}
	if len(fresh) > maxScreened {
		log.Info("screening only the newest candidates", "candidates", len(fresh), "screened", maxScreened)
		fresh = slices.SortedStableFunc(slices.Values(fresh), newerFirst)[:maxScreened]
	}
	return byTitles(ctx, p, t, fresh, quota, log)
}

// byKeywords keeps the papers whose title or abstract mentions a keyword, most mentions first.
func byKeywords(papers []catalog.Candidate, keywords []string, quota int) []catalog.Candidate {
	type scored struct {
		paper catalog.Candidate
		hits  int
	}
	var matches []scored
	for _, c := range papers {
		text := strings.ToLower(c.Title + " " + c.Abstract)
		hits := 0
		for _, k := range keywords {
			if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
				hits += strings.Count(text, k)
			}
		}
		if hits > 0 {
			matches = append(matches, scored{c, hits})
		}
	}
	slices.SortStableFunc(matches, func(a, b scored) int {
		return cmp.Or(cmp.Compare(b.hits, a.hits), cmp.Compare(b.paper.Signals["hfUpvotes"], a.paper.Signals["hfUpvotes"]), newerFirst(a.paper, b.paper))
	})
	out := make([]catalog.Candidate, 0, min(quota, len(matches)))
	for _, m := range matches[:min(quota, len(matches))] {
		out = append(out, m.paper)
	}
	return out
}

// byTitles runs one cheap LLM pass over the titles, in batches. Each batch picks its share of the
// quota, twice over, and the picks merge rank by rank so no batch crowds out the others.
func byTitles(ctx context.Context, p asker, t config.Topic, fresh []catalog.Candidate, quota int, log *slog.Logger) ([]catalog.Candidate, error) {
	batches := slices.Collect(slices.Chunk(fresh, screenBatchSize))
	picks := make([][]int, len(batches))
	errs := make([]error, len(batches))
	var wg sync.WaitGroup
	for i, batch := range batches {
		want := min(len(batch), (2*quota*len(batch)+len(fresh)-1)/len(fresh))
		wg.Go(func() {
			titles := make([]string, len(batch))
			for j, c := range batch {
				titles[j] = c.Title
			}
			reply, err := p.ask(ctx, llm.ScreenPrompt(llmTopic(t), titles, want))
			if err != nil {
				errs[i] = err
				return
			}
			picked, ok := llm.ParseSelection(reply, len(batch))
			if !ok {
				errs[i] = errors.New("the reply held no list of picks")
				return
			}
			picks[i] = picked[:min(len(picked), want)]
		})
	}
	wg.Wait()
	failed := 0
	for i, err := range errs {
		if err != nil {
			failed++
			log.Warn("screening batch failed", "batch", i+1, "of", len(batches), "err", err)
		}
	}
	if failed == len(batches) {
		return nil, errors.Join(errs...)
	}
	var out []catalog.Candidate
	for rank := 0; len(out) < quota; rank++ {
		added := false
		for i, picked := range picks {
			if rank < len(picked) && len(out) < quota {
				out = append(out, batches[i][picked[rank]-1])
				added = true
			}
		}
		if !added {
			break
		}
	}
	return out, nil
}

func newerFirst(a, b catalog.Candidate) int {
	return cmp.Or(cmp.Compare(b.Published, a.Published), cmp.Compare(a.ID, b.ID))
}
