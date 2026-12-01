// Package pipeline runs a refresh: for each topic it fetches candidates, drops what the topic
// already published, screens the rest down to the daily cap, and rates them, and then it
// publishes every topic's days as the catalog's next generation.
package pipeline

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/atomicfile"
	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/config"
	"github.com/mbdalpha/paper-feed/server/internal/httpx"
	"github.com/mbdalpha/paper-feed/server/internal/llm"
	"github.com/mbdalpha/paper-feed/server/internal/sources"
)

const (
	// maxAttempts is how many replies may leave a paper out before it is no longer sent.
	maxAttempts          = 3
	rateBatchSize        = 20
	screenBatchSize      = 200
	tagVocabulary        = 60
	publishedHorizonDays = 400
)

type Runner struct {
	Config    *config.Config
	HTTP      *httpx.Client
	Providers map[string]*llm.Provider
	Now       func() time.Time
	Log       *slog.Logger
}

func New(cfg *config.Config, client *httpx.Client, log *slog.Logger) *Runner {
	providers := map[string]*llm.Provider{}
	for name, spec := range cfg.Providers {
		providers[name] = llm.New(name, spec, client)
	}
	return &Runner{Config: cfg, HTTP: client, Providers: providers, Now: time.Now, Log: log}
}

// Refresh runs every topic once and publishes the result as one new catalog generation, which
// goes live in one step once it passes the validator. Topics run independently: one that fails,
// or whose days fail the contract, keeps the live days of its index entry that pass it, and the
// others publish. A topic's state is saved only once the generation holding its papers is live.
// Running it again the same day rates only what earlier runs left undone.
func (r *Runner) Refresh(ctx context.Context) error {
	cfg := r.Config
	unlock, err := lock(cfg.Server.StateDir)
	if err != nil {
		return err
	}
	defer unlock()

	for _, dir := range []string{cfg.Server.StateDir, filepath.Join(cfg.Server.StateDir, "topics")} {
		if err := atomicfile.RemoveTemps(dir); err != nil {
			return err
		}
	}
	now := r.Now().UTC()
	live, err := catalog.Public{Dir: cfg.Server.PublicDir}.Open(now)
	if err != nil {
		return err
	}

	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	oldest := today.AddDate(0, 0, 1-cfg.Server.RetentionDays).Format(time.DateOnly)
	env := sources.NewEnv(r.HTTP, today, r.Log, cfg.Pacing.Sources())
	idx := catalog.Index{Schema: catalog.Schema, Name: cfg.Server.Name, Topics: make([]catalog.IndexTopic, len(cfg.Topics))}
	changed := map[string][]byte{}
	states := make([]*topicState, len(cfg.Topics))
	var errs []error
	for i, t := range cfg.Topics {
		log := r.Log.With("topic", t.ID)
		run, err := r.refreshTopic(ctx, env, live, t, oldest, log)
		if err == nil {
			if err = live.CheckTopic(run.entry, run.changed); err != nil {
				err = fmt.Errorf("its days fail the contract:\n%w", err)
			}
		}
		if err != nil {
			log.Error("topic failed", "err", err)
			errs = append(errs, fmt.Errorf("topic %s: %w", t.ID, err))
			idx.Topics[i] = previousEntry(live, t, oldest, log)
			continue
		}
		idx.Topics[i], states[i] = run.entry, &run.state
		maps.Copy(changed, run.changed)
	}
	if err := live.Publish(idx, changed, r.Now); err != nil {
		return errors.Join(append(errs, fmt.Errorf("publishing: %w", err))...)
	}
	for i, st := range states {
		if st != nil {
			if err := saveState(cfg.Server.StateDir, cfg.Topics[i].ID, *st); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := r.removeRetired(live); err != nil {
		errs = append(errs, fmt.Errorf("removing retired topics' state: %w", err))
	}
	return errors.Join(errs...)
}

// topicRun is what refreshing one topic produced, applied once every topic has run.
type topicRun struct {
	entry catalog.IndexTopic
	// changed holds the new content of today's day file, by path, when it changed.
	changed map[string][]byte
	state   topicState
}

// refreshTopic rates the topic's new papers and returns its next index entry: its live days from
// oldest on, with today's as it will be once published.
func (r *Runner) refreshTopic(ctx context.Context, env *sources.Env, live *catalog.Live, t config.Topic, oldest string, log *slog.Logger) (topicRun, error) {
	run := topicRun{entry: catalog.IndexTopic{ID: t.ID, Name: t.Name, Description: t.Description, Days: []catalog.DayRef{}}}
	stateDir := r.Config.Server.StateDir
	date := env.Today.Format(time.DateOnly)
	st, err := loadState(stateDir, t.ID)
	if err != nil {
		return run, err
	}
	// The live day files are the record of what was published, so they also repair a state file
	// that a crash kept from being saved after its generation went live.
	todays := catalog.Day{Schema: catalog.Schema, Topic: t.ID, Date: date, Papers: []catalog.Paper{}}
	var todaysRaw []byte
	tagCounts := map[string]int{}
	days, err := liveDays(live, t.ID, oldest)
	if err != nil {
		return run, err
	}
	for _, d := range days {
		for _, p := range d.day.Papers {
			if _, ok := st.Published[p.ID]; !ok {
				st.Published[p.ID] = d.date
			}
			for _, tag := range p.Tags {
				tagCounts[tag]++
			}
		}
		if d.date == date {
			todays, todaysRaw = d.day, d.raw
		} else {
			run.entry.Days = append(run.entry.Days, catalog.Ref(t.ID, d.date, d.day, d.raw))
		}
	}

	candidates, err := r.fetch(ctx, env, t, log)
	if err != nil {
		return run, err
	}
	var fresh []catalog.Candidate
	for _, c := range candidates {
		if d, ok := st.Published["openalex:"+c.Work]; ok && c.Work != "" {
			st.Published[c.ID] = cmp.Or(st.Published[c.ID], d)
		}
		if _, done := st.Published[c.ID]; !done && st.Attempts[c.ID] < maxAttempts {
			fresh = append(fresh, c)
		}
	}
	quota := max(t.MaxPerDay-len(todays.Papers), 0)
	log.Info("fetched", "candidates", len(candidates), "unpublished", len(fresh), "quota", quota)

	var rated []catalog.Paper
	var leftOut []string
	if quota > 0 && len(fresh) > 0 {
		b, err := loadBudget(stateDir, t.ID, t.MaxLLMRequests, r.Now)
		if err != nil {
			return run, err
		}
		ask := asker{r.Providers[t.Provider], b.spend}
		shortlist, err := screen(ctx, ask, t, fresh, quota, log)
		if err != nil {
			return run, fmt.Errorf("screening: %w", err)
		}
		if rated, leftOut, err = rate(ctx, ask, t, shortlist, topTags(tagCounts), log); err != nil {
			return run, fmt.Errorf("rating: %w", err)
		}
		log.Info("rated", "shortlist", len(shortlist), "rated", len(rated), "left_out", len(leftOut))
	}
	if len(rated) > 0 {
		todays.Papers = append(todays.Papers, rated...)
		slices.SortStableFunc(todays.Papers, func(a, b catalog.Paper) int {
			return cmp.Or(cmp.Compare(b.Importance, a.Importance), cmp.Compare(a.ID, b.ID))
		})
		if todaysRaw, err = catalog.Encode(todays); err != nil {
			return run, err
		}
		run.changed = map[string][]byte{catalog.DayPath(t.ID, date): todaysRaw}
	}
	if todaysRaw != nil {
		run.entry.Days = append(run.entry.Days, catalog.Ref(t.ID, date, todays, todaysRaw))
	}
	slices.SortFunc(run.entry.Days, func(a, b catalog.DayRef) int { return cmp.Compare(b.Date, a.Date) })

	offered := map[string]bool{}
	for _, c := range candidates {
		offered[c.ID] = true
	}
	for _, p := range rated {
		st.Published[p.ID] = date
		delete(st.Attempts, p.ID)
	}
	for _, id := range leftOut {
		st.Attempts[id]++
	}
	for id := range st.Attempts {
		if !offered[id] {
			delete(st.Attempts, id)
		}
	}
	horizon := env.Today.AddDate(0, 0, -publishedHorizonDays).Format(time.DateOnly)
	for id, d := range st.Published {
		if d < horizon {
			delete(st.Published, id)
		}
	}
	run.state = st
	return run, nil
}

// fetch returns the topic's candidates, deduplicated by id. A failing source is logged and
// skipped, and the topic fails only when every source failed and none returned anything.
func (r *Runner) fetch(ctx context.Context, env *sources.Env, t config.Topic, log *slog.Logger) ([]catalog.Candidate, error) {
	var all []catalog.Candidate
	var errs []error
	for i, s := range t.Sources {
		got, err := sources.Fetch(ctx, env, s)
		all = append(all, got...)
		if err != nil {
			err = fmt.Errorf("source %d (%s): %w", i+1, s.Type, err)
			errs = append(errs, err)
			log.Warn("source failed", "kept", len(got), "err", err)
		}
	}
	if len(errs) == len(t.Sources) && len(all) == 0 {
		return nil, errors.Join(errs...)
	}
	return merge(all), nil
}

// merge keeps the first record of each id, filling its gaps from later ones and keeping the
// largest value of each signal.
func merge(all []catalog.Candidate) []catalog.Candidate {
	at := map[string]int{}
	var out []catalog.Candidate
	for _, c := range all {
		i, seen := at[c.ID]
		if !seen {
			at[c.ID] = len(out)
			out = append(out, c)
			continue
		}
		m := &out[i]
		if m.Abstract == "" {
			m.Abstract = c.Abstract
		}
		if len(m.Authors) == 0 {
			m.Authors = c.Authors
		}
		if len(m.Categories) == 0 {
			m.Categories = c.Categories
		}
		if m.PDFURL == nil {
			m.PDFURL = c.PDFURL
		}
		if m.Work == "" {
			m.Work = c.Work
		}
		for k, v := range c.Signals {
			if m.Signals == nil {
				m.Signals = map[string]float64{}
			}
			m.Signals[k] = max(m.Signals[k], v)
		}
	}
	return out
}

// rate rates the shortlist in concurrent batches and returns the papers it rated and the ids the
// replies left out. A batch whose reply rates none of its papers fails like an HTTP error, so a
// broken reply never uses up the papers' attempts. Rating fails only when every batch failed.
func rate(ctx context.Context, p asker, t config.Topic, shortlist []catalog.Candidate, tags []string, log *slog.Logger) ([]catalog.Paper, []string, error) {
	type result struct {
		rated   []catalog.Paper
		leftOut []string
		err     error
	}
	batches := slices.Collect(slices.Chunk(shortlist, rateBatchSize))
	results := make([]result, len(batches))
	var wg sync.WaitGroup
	for i, batch := range batches {
		wg.Go(func() {
			ratings, err := p.provider.Rate(ctx, llm.RatePrompt(llmTopic(t), batch, tags), len(batch), p.spend)
			if err != nil {
				results[i].err = err
				return
			}
			if len(ratings) == 0 {
				results[i].err = fmt.Errorf("the reply rated none of the %d papers", len(batch))
				return
			}
			for j, c := range batch {
				if rating, ok := ratings[j+1]; ok {
					results[i].rated = append(results[i].rated, c.Rated(rating))
				} else {
					results[i].leftOut = append(results[i].leftOut, c.ID)
				}
			}
		})
	}
	wg.Wait()
	var rated []catalog.Paper
	var leftOut []string
	var errs []error
	for i, res := range results {
		if res.err != nil {
			log.Warn("rating batch failed", "batch", i+1, "of", len(batches), "err", res.err)
			errs = append(errs, res.err)
		}
		rated = append(rated, res.rated...)
		leftOut = append(leftOut, res.leftOut...)
	}
	if len(errs) > 0 && len(errs) == len(batches) {
		return nil, nil, errors.Join(errs...)
	}
	return rated, leftOut, nil
}

// topTags returns the topic's most used tags, so new ratings reuse its vocabulary.
func topTags(counts map[string]int) []string {
	tags := make([]string, 0, len(counts))
	for tag := range counts {
		tags = append(tags, tag)
	}
	slices.SortFunc(tags, func(a, b string) int { return cmp.Or(cmp.Compare(counts[b], counts[a]), cmp.Compare(a, b)) })
	return tags[:min(len(tags), tagVocabulary)]
}

func llmTopic(t config.Topic) llm.Topic { return llm.Topic{Name: t.Name, Description: t.Description} }

// asker sends a topic's prompts to its provider, each try paid from the topic's daily budget.
type asker struct {
	provider *llm.Provider
	spend    func() error
}

func (a asker) ask(ctx context.Context, prompt string) (string, error) {
	return a.provider.Complete(ctx, prompt, a.spend)
}
