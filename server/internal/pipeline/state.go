package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/atomicfile"
)

// topicState is what a topic remembers beyond its day files, in <state_dir>/topics/<id>.json.
type topicState struct {
	// Published maps each paper the topic has published to its day, kept for publishedHorizonDays
	// so a paper that a source returns again after its day file was pruned is not published twice.
	Published map[string]string `json:"published"`
	// Attempts counts the replies that left each unrated paper out.
	Attempts map[string]int `json:"attempts"`
}

func statePath(stateDir, topic string) string {
	return filepath.Join(stateDir, "topics", topic+".json")
}

func loadState(stateDir, topic string) (topicState, error) {
	st := topicState{Published: map[string]string{}, Attempts: map[string]int{}}
	raw, err := os.ReadFile(statePath(stateDir, topic))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, fmt.Errorf("%s: %w", statePath(stateDir, topic), err)
	}
	if st.Published == nil {
		st.Published = map[string]string{}
	}
	if st.Attempts == nil {
		st.Attempts = map[string]int{}
	}
	return st, nil
}

func saveState(stateDir, topic string, st topicState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return atomicfile.Write(statePath(stateDir, topic), append(data, '\n'), 0o644)
}

// budget counts a topic's LLM requests per UTC day, every retry included, in
// <state_dir>/topics/<id>.requests.json. Each request is counted on disk before it is sent, so
// neither a crash nor a second run the same day gets requests back. A request counts for the
// day it is sent on, even in a run that started the day before.
type budget struct {
	mu    sync.Mutex
	path  string
	limit int
	now   func() time.Time
	used  dayRequests
}

type dayRequests struct {
	Date     string `json:"date"`
	Requests int    `json:"requests"`
}

func budgetPath(stateDir, topic string) string {
	return filepath.Join(stateDir, "topics", topic+".requests.json")
}

func loadBudget(stateDir, topic string, limit int, now func() time.Time) (*budget, error) {
	b := &budget{path: budgetPath(stateDir, topic), limit: limit, now: now}
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &b.used); err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	return b, nil
}

// spend counts one request, or fails when the day's requests are spent.
func (b *budget) spend() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if date := b.now().UTC().Format(time.DateOnly); b.used.Date != date {
		b.used = dayRequests{Date: date}
	}
	if b.used.Requests >= b.limit {
		return fmt.Errorf("the topic sent all %d of its LLM requests for %s", b.limit, b.used.Date)
	}
	b.used.Requests++
	data, err := json.Marshal(b.used)
	if err != nil {
		return err
	}
	return atomicfile.Write(b.path, append(data, '\n'), 0o644)
}

// lock holds an exclusive lock on <state_dir>/refresh.lock until the returned func runs or the
// process exits, so two refreshes never interleave and a crash leaves no stale lock.
func lock(stateDir string) (func(), error) {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(stateDir, "refresh.lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another refresh is running")
		}
		return nil, err
	}
	return func() { f.Close() }, nil
}
