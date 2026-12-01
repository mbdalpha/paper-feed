package pipeline

import (
	"cmp"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mbdalpha/paper-feed/server/internal/catalog"
	"github.com/mbdalpha/paper-feed/server/internal/config"
)

// liveDay is a day file of the live catalog.
type liveDay struct {
	date string
	day  catalog.Day
	raw  []byte
}

// liveDays reads the topic's days that the live index lists from oldest on. A day that cannot be
// read is left out, and its error returned with the days that could.
func liveDays(live *catalog.Live, topic, oldest string) ([]liveDay, error) {
	var days []liveDay
	var errs []error
	for _, entry := range live.Index().Topics {
		if entry.ID != topic {
			continue
		}
		for _, ref := range entry.Days {
			if ref.Date < oldest {
				continue
			}
			day, raw, err := live.ReadDay(topic, ref.Date)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			days = append(days, liveDay{ref.Date, day, raw})
		}
	}
	return days, errors.Join(errs...)
}

// previousEntry is the live entry of a topic that failed this run, without the days before oldest.
// Each day's ref comes from the live file's bytes, and a day that cannot be read or that fails the
// contract is left out, so the entry passes CheckTopic and lists only files the new generation
// holds as listed.
func previousEntry(live *catalog.Live, t config.Topic, oldest string, log *slog.Logger) catalog.IndexTopic {
	entry := catalog.IndexTopic{ID: t.ID, Name: t.Name, Description: t.Description, Days: []catalog.DayRef{}}
	days, err := liveDays(live, t.ID, oldest)
	if err != nil {
		log.Warn("leaving out live days that cannot be read", "err", err)
	}
	slices.SortFunc(days, func(a, b liveDay) int { return cmp.Compare(b.date, a.date) })
	for _, d := range days {
		next := entry
		next.Days = append(slices.Clone(entry.Days), catalog.Ref(t.ID, d.date, d.day, d.raw))
		if err := live.CheckTopic(next, nil); err != nil {
			log.Warn("leaving out a live day that fails the contract", "date", d.date, "err", err)
			continue
		}
		entry = next
	}
	return entry
}

// removeRetired removes the state files of topics no longer configured, once no generation on disk
// lists them.
func (r *Runner) removeRetired(live *catalog.Live) error {
	configured := map[string]bool{}
	for _, t := range r.Config.Topics {
		configured[t.ID] = true
	}
	dir := filepath.Join(r.Config.Server.StateDir, "topics")
	files, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, f := range files {
		topic := strings.TrimSuffix(strings.TrimSuffix(f.Name(), ".json"), ".requests")
		if configured[topic] || live.Lists(topic) || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		if err := os.Remove(filepath.Join(dir, f.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
