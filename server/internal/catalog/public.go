package catalog

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/mbdalpha/paper-feed/server/internal/atomicfile"
)

// Grace is how long a day file stays downloadable after it leaves the index (docs/catalog-v1.md),
// and so how long a replaced generation stays on disk.
const Grace = 24 * time.Hour

// Public is the public directory. It holds the catalog as immutable generations:
//
//	v1 -> .generations/<n>/v1    the live generation, as a relative symlink
//	.generations/<n>/v1/         a whole catalog that passed Validate
//	.generations/<n>/replaced    when generation n stopped being live
//
// Publish builds the next generation beside the live one and switches v1 to it with one rename,
// so every path resolves in one whole generation, and a crash at any point leaves v1 naming one.
// A plain v1 directory from before generations becomes the generation the first one replaces.
// Only the day files its index lists carry over: a file it had already unlisted is not kept for
// the rest of its Grace, so migration starts that clock fresh.
// Names that start with a dot are never served. Open and Publish run only under the refresh lock.
type Public struct {
	Dir string
	// halt, set in tests, runs at each step of Open and Publish, to stop there as a crash would.
	halt func(step string)
}

func (p Public) step(name string) {
	if p.halt != nil {
		p.halt(name)
	}
}

func (p Public) link() string        { return filepath.Join(p.Dir, "v1") }
func (p Public) generations() string { return filepath.Join(p.Dir, ".generations") }
func (p Public) generation(n int) string {
	return filepath.Join(p.generations(), strconv.Itoa(n))
}

// target is what v1 links to for generation n.
func target(n int) string { return ".generations/" + strconv.Itoa(n) + "/v1" }

// tree is one v1/ directory and its index.
type tree struct {
	dir string
	idx Index
}

// Live is the public directory as Open left it, for one Publish.
type Live struct {
	pub Public
	// n is the live generation. It is 0 when nothing is published yet, or when v1 is a plain
	// directory from before generations, and plain says which.
	n     int
	plain bool
	// index is the live index as published, or nil.
	index []byte
	// trees are the live catalog, if any, then the generations replaced less than Grace ago,
	// newest first.
	trees []tree
	next  int
}

// Open removes what interrupted runs left: temp symlinks, generations that never went live, and
// generations replaced Grace or more before now. It returns the live catalog.
func (p Public) Open(now time.Time) (*Live, error) {
	if err := os.MkdirAll(p.generations(), 0o755); err != nil {
		return nil, err
	}
	temps, err := filepath.Glob(filepath.Join(p.Dir, ".*.tmp"))
	if err != nil {
		return nil, err
	}
	for _, temp := range temps {
		if err := os.RemoveAll(temp); err != nil {
			return nil, err
		}
	}
	l := &Live{pub: p, next: 1}
	info, err := os.Lstat(p.link())
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	case info.Mode().Type() == fs.ModeSymlink:
		to, err := os.Readlink(p.link())
		if err != nil {
			return nil, err
		}
		n, ok := number(filepath.Base(filepath.Dir(to)))
		if !ok || to != target(n) {
			return nil, fmt.Errorf("%s links to %s, which is no generation", p.link(), to)
		}
		l.n = n
	case info.IsDir():
		l.plain = true
	default:
		return nil, fmt.Errorf("%s is neither a directory nor a symlink", p.link())
	}

	entries, err := os.ReadDir(p.generations())
	if err != nil {
		return nil, err
	}
	var kept []int
	for _, e := range entries {
		n, ok := number(e.Name())
		if !ok {
			// A removal that stopped partway.
			if err := os.RemoveAll(filepath.Join(p.generations(), e.Name())); err != nil {
				return nil, err
			}
			continue
		}
		if n == l.n {
			kept = append(kept, n)
			continue
		}
		replaced, err := replacedAt(p.generation(n))
		if err != nil {
			return nil, err
		}
		switch {
		case replaced.IsZero() && n > l.n:
			// v1 only ever moves to a newer generation, so this one never went live.
			err = p.remove(n)
		case replaced.IsZero():
			// It went live, and the run that replaced it stopped before recording when.
			err = markReplaced(p.generation(n), now)
			kept = append(kept, n)
		case now.Sub(replaced) >= Grace:
			err = p.remove(n)
		default:
			kept = append(kept, n)
		}
		if err != nil {
			return nil, err
		}
	}
	if l.n > 0 && !slices.Contains(kept, l.n) {
		return nil, fmt.Errorf("%s links to generation %d, which is missing", p.link(), l.n)
	}

	if l.plain {
		t, raw, err := readTree(p.link())
		if err != nil {
			return nil, err
		}
		l.trees, l.index = append(l.trees, t), raw
	}
	slices.SortFunc(kept, func(a, b int) int { return cmp.Compare(b, a) })
	for _, n := range kept {
		t, raw, err := readTree(filepath.Join(p.generation(n), "v1"))
		if err != nil {
			return nil, err
		}
		if n == l.n {
			if raw == nil {
				return nil, fmt.Errorf("the live generation %d has no index", n)
			}
			l.index = raw
		}
		l.trees = append(l.trees, t)
		l.next = max(l.next, n+1)
	}
	return l, nil
}

// remove deletes generation n. It is renamed first, so a removal that stops partway never leaves
// a generation with files missing.
func (p Public) remove(n int) error {
	gone := p.generation(n) + ".removing"
	if err := os.Rename(p.generation(n), gone); err != nil {
		return err
	}
	if err := syncDir(p.generations()); err != nil {
		return err
	}
	p.step("removing")
	return os.RemoveAll(gone)
}

func (l *Live) live() (tree, bool) {
	if l.n == 0 && !l.plain {
		return tree{}, false
	}
	return l.trees[0], true
}

// Index returns the live index, or an empty one before the first Publish.
func (l *Live) Index() Index {
	t, _ := l.live()
	return t.idx
}

// ReadDay returns a day file of the live catalog and its bytes.
func (l *Live) ReadDay(topic, date string) (Day, []byte, error) {
	t, ok := l.live()
	path := DayPath(topic, date)
	if !ok || !TopicID.MatchString(topic) || !validDate(date) {
		return Day{}, nil, fmt.Errorf("%s: %w", path, fs.ErrNotExist)
	}
	raw, err := os.ReadFile(filepath.Join(t.dir, filepath.FromSlash(path)))
	if err != nil {
		return Day{}, nil, err
	}
	var day Day
	if err := json.Unmarshal(raw, &day); err != nil {
		return Day{}, nil, fmt.Errorf("%s: %w", path, err)
	}
	return day, raw, nil
}

// Lists reports whether the live catalog, or a generation replaced less than Grace ago, lists topic.
func (l *Live) Lists(topic string) bool {
	for _, t := range l.trees {
		for _, entry := range t.idx.Topics {
			if entry.ID == topic {
				return true
			}
		}
	}
	return false
}

// CheckTopic checks entry, one topic of an index for Publish, and the day files it lists, read as
// Publish would read them: from changed, by path, or else from the live catalog. It applies the
// rules Validate applies to each topic.
func (l *Live) CheckTopic(entry IndexTopic, changed map[string][]byte) error {
	live, ok := l.live()
	return validateTopic(entry, func(path string) ([]byte, error) {
		if data, found := changed[path]; found {
			return data, nil
		}
		if !ok {
			return nil, fs.ErrNotExist
		}
		return os.ReadFile(filepath.Join(live.dir, filepath.FromSlash(path)))
	})
}

// Publish makes idx the next generation and switches v1 to it once it passes Validate. The day
// files in changed, by path, are written new, and every other day file idx lists is linked from
// the live catalog. The generation also keeps each day file that the live catalog, or a generation
// replaced less than Grace ago, lists and idx does not, so a file stays downloadable for Grace after
// it leaves the index. idx keeps the live generatedAt when nothing else in it changed. now is read
// once for generatedAt and again once v1 has switched, to record when the live generation was
// replaced, so a slow refresh does not shorten its Grace.
func (l *Live) Publish(idx Index, changed map[string][]byte, now func() time.Time) error {
	live, _ := l.live()
	idx.GeneratedAt = live.idx.GeneratedAt
	index, err := Encode(idx)
	if err != nil {
		return err
	}
	if !bytes.Equal(index, l.index) {
		idx.GeneratedAt = now().UTC().Format(time.RFC3339)
		if index, err = Encode(idx); err != nil {
			return err
		}
	}

	n := l.next
	if l.plain {
		// The plain directory becomes generation l.next once n replaces it.
		n++
	}
	root := filepath.Join(l.pub.generation(n), "v1")
	has := map[string]bool{}
	for _, t := range idx.Topics {
		for _, d := range t.Days {
			if data, ok := changed[d.Path]; ok {
				err = create(root, d.Path, data)
			} else {
				err = link(live.dir, root, d.Path)
			}
			if err != nil {
				return err
			}
			has[d.Path] = true
		}
	}
	for _, t := range l.trees {
		for _, entry := range t.idx.Topics {
			for _, d := range entry.Days {
				if has[d.Path] || !TopicID.MatchString(entry.ID) || !validDate(d.Date) || d.Path != DayPath(entry.ID, d.Date) {
					continue
				}
				if err := link(t.dir, root, d.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				has[d.Path] = true
			}
		}
	}
	if err := create(root, "index.json", index); err != nil {
		return err
	}
	l.pub.step("written")
	if err := syncTree(l.pub.generation(n)); err != nil {
		return err
	}
	if err := Validate(os.DirFS(l.pub.generation(n))); err != nil {
		return fmt.Errorf("generation %d fails the contract, so v1 stays where it is:\n%w", n, err)
	}
	l.pub.step("validated")

	replaced, temp := l.n, filepath.Join(l.pub.Dir, ".v1."+strconv.Itoa(n)+".tmp")
	if l.plain {
		// rename cannot put a symlink over a directory, so the symlink starts where the plain
		// directory's generation keeps its tree, and the two swap names in one step.
		replaced, temp = l.next, filepath.Join(l.pub.generation(l.next), "v1")
		if err := os.Mkdir(l.pub.generation(l.next), 0o755); err != nil {
			return err
		}
		if err := syncDir(l.pub.generations()); err != nil {
			return err
		}
	}
	if err := os.Symlink(target(n), temp); err != nil {
		return err
	}
	if l.plain {
		err = exchange(temp, l.pub.link())
	} else {
		err = os.Rename(temp, l.pub.link())
	}
	if err != nil {
		return err
	}
	if err := errors.Join(syncDir(l.pub.Dir), syncDir(filepath.Dir(temp))); err != nil {
		return err
	}
	l.pub.step("switched")
	if replaced > 0 {
		return markReplaced(l.pub.generation(replaced), now())
	}
	return nil
}

// number reads a generation's directory name.
func number(name string) (int, bool) {
	n, err := strconv.Atoi(name)
	return n, err == nil && n > 0 && strconv.Itoa(n) == name
}

// readTree reads the v1/ directory dir. Its index is optional, since a plain v1 directory from
// before generations may not have one yet.
func readTree(dir string) (tree, []byte, error) {
	t := tree{dir: dir}
	raw, err := os.ReadFile(filepath.Join(dir, "index.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return t, nil, nil
	}
	if err != nil {
		return t, nil, err
	}
	if err := json.Unmarshal(raw, &t.idx); err != nil {
		return t, nil, fmt.Errorf("%s: %w", filepath.Join(dir, "index.json"), err)
	}
	return t, raw, nil
}

func replacedPath(gen string) string { return filepath.Join(gen, "replaced") }

// replacedAt returns when generation gen stopped being live, or zero when it has not recorded it.
func replacedAt(gen string) (time.Time, error) {
	raw, err := os.ReadFile(replacedPath(gen))
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	at, err := time.Parse(time.RFC3339Nano, string(bytes.TrimSpace(raw)))
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %w", replacedPath(gen), err)
	}
	return at, nil
}

func markReplaced(gen string, now time.Time) error {
	return atomicfile.Write(replacedPath(gen), []byte(now.UTC().Format(time.RFC3339Nano)+"\n"), 0o644)
}

// create writes data to rel under root, as a new file, and syncs it.
func create(root, rel string, data []byte) error {
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// link puts from's file at rel under root as a hard link, or as a copy where hard links fail.
// Generations never change a file, so a link shares bytes that stay the same.
func link(from, root, rel string) error {
	src := filepath.Join(from, filepath.FromSlash(rel))
	dst := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	err := os.Link(src, dst)
	if err == nil || errors.Is(err, fs.ErrNotExist) {
		return err
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return create(root, rel, data)
}

// syncTree syncs every directory under dir, and dir's parent, so the entries in them are on disk.
func syncTree(dir string) error {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			return err
		}
		return syncDir(path)
	})
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(dir))
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
