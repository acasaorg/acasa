package hostd

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const auditFile = "audit.jsonl"

// entry is one line of the audit log. Never put a password, a code or a hash in
// it. Fields are only ever added, because an older version must be able to read
// what a newer one wrote.
type entry struct {
	Number    int64             `json:"number"`
	Time      time.Time         `json:"time"`
	Version   string            `json:"version"`
	StartedAs int64             `json:"started_as,omitempty"`
	Action    string            `json:"action"`
	Result    string            `json:"result"`
	ProvenBy  string            `json:"proven_by,omitempty"`
	Details   map[string]string `json:"details,omitempty"`

	place place
}

// auditLog only ever grows.
type auditLog struct {
	mu       sync.Mutex
	path     string
	file     *os.File // nil when it can't be opened. Every add tries again
	last     int64
	halfLine bool          // the file ends in the middle of a line
	failed   bool          // the last add didn't work
	added    chan struct{} // closed when there is a new entry. nil when nobody waits

	// Where each entry is, so that a page of a long log doesn't read all of it.
	places  []place
	damaged int   // lines that can't be read
	size    int64 // of the file, when places was made
}

// place is a line of the log.
type place struct {
	number, offset int64
	length         int
}

func (l *auditLog) open() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.openLocked()
}

// broken reports whether the next change will probably be refused.
func (l *auditLog) broken() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.openLocked() != nil || l.failed
}

func (l *auditLog) openLocked() error {
	if l.file != nil {
		return nil
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if err := errors.Join(l.index(), syncFolder(filepath.Dir(l.path))); err != nil {
		return errors.Join(err, f.Close())
	}
	l.file = f
	return nil
}

// add writes an entry and returns its number once it is on the disk.
func (l *auditLog) add(e entry) (number int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.openLocked(); err != nil {
		return 0, err
	}
	defer func() { l.failed = err != nil }()
	e.Number = l.last + 1
	if e.Result == resultStarted {
		e.StartedAs = e.Number
	}
	line, err := json.Marshal(e)
	if err != nil {
		return 0, err
	}
	line = append(line, '\n')
	if l.halfLine {
		line = append([]byte{'\n'}, line...)
	}
	at := place{number: e.Number, offset: l.size, length: len(line)}
	l.halfLine = true // until all of it is written
	if _, err := l.file.Write(line); err != nil {
		return 0, err // the size is wrong now, so the next list looks at everything
	}
	l.halfLine = false
	l.last = e.Number // also when the flush fails, because the line may be there
	l.places, l.size = append(l.places, at), l.size+int64(len(line))
	if l.added != nil {
		close(l.added)
		l.added = nil
	}
	return e.Number, l.file.Sync()
}

// list returns the entries after a number, oldest first, and how many lines of
// the whole log can't be read. With before, it returns the last ones that are
// older than that, and otherwise the first ones.
func (l *auditLog) list(after, before int64, limit int) (entries []entry, damaged int, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	info, err := os.Stat(l.path)
	if err != nil {
		return nil, 0, err
	}
	if info.Size() != l.size { // somebody else wrote to it, or only half a line was written
		if err := l.index(); err != nil {
			return nil, 0, err
		}
	}
	entries, err = l.fetch(l.choose(after, before, limit))
	if errors.Is(err, errMoved) {
		if err := l.index(); err != nil {
			return nil, 0, err
		}
		entries, err = l.fetch(l.choose(after, before, limit))
	}
	return entries, l.damaged, err
}

func (l *auditLog) choose(after, before int64, limit int) (chosen []place) {
	if before <= 0 {
		for _, p := range l.places {
			if len(chosen) == limit {
				break
			}
			if p.number > after {
				chosen = append(chosen, p)
			}
		}
		return chosen
	}
	for _, p := range slices.Backward(l.places) {
		if len(chosen) == limit {
			break
		}
		if p.number > after && p.number < before {
			chosen = append(chosen, p)
		}
	}
	slices.Reverse(chosen)
	return chosen
}

var errMoved = errors.New("the audit log was changed by somebody else")

func (l *auditLog) fetch(places []place) ([]entry, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	entries := make([]entry, len(places))
	for i, p := range places {
		line := make([]byte, p.length)
		if _, err := f.ReadAt(line, p.offset); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if json.Unmarshal(line, &entries[i]) != nil || entries[i].Number != p.number {
			return nil, errMoved
		}
	}
	return entries, nil
}

// index reads the whole log once and remembers where everything is.
func (l *auditLog) index() error {
	info, err := os.Stat(l.path)
	if err != nil {
		return err
	}
	l.places, l.damaged, l.size, l.halfLine = nil, 0, info.Size(), false
	var all []place
	err = l.read(func(e entry) { all = append(all, e.place) }, func() { l.damaged++ }, &l.halfLine)
	l.places = growing(all)
	l.damaged += len(all) - len(l.places)
	if n := len(l.places); n > 0 {
		l.last = max(l.last, l.places[n-1].number)
	}
	if err != nil {
		l.size = -1 // try again next time
	}
	return err
}

// growing leaves out the places with a wrong number. Numbers only grow, so it keeps
// the longest row that does, which hides as few entries as possible.
func growing(all []place) []place {
	isWhole := true
	for i := 1; i < len(all) && isWhole; i++ {
		isWhole = all[i-1].number < all[i].number
	}
	if isWhole {
		return all // nearly always
	}
	// ends[n] is the end of a row of n+1 places, the one with the smallest number.
	// before[i] is what comes before place i in its row.
	var ends []int
	before := make([]int, len(all))
	for i, p := range all {
		n, _ := slices.BinarySearchFunc(ends, p.number, func(end int, number int64) int {
			return cmp.Compare(all[end].number, number)
		})
		if n > 0 {
			before[i] = ends[n-1]
		}
		if n == len(ends) {
			ends = append(ends, i)
		} else {
			ends[n] = i
		}
	}
	row := make([]place, len(ends))
	i := ends[len(ends)-1]
	for n := range slices.Backward(row) {
		row[n] = all[i]
		i = before[i]
	}
	return row
}

// largestNumber is one that no log ever reaches. Counting on from a larger one
// would soon end.
const largestNumber = 1 << 53

func (l *auditLog) read(good func(entry), bad func(), halfLine *bool) error {
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	var offset int64
	for r := bufio.NewReader(f); ; {
		line, err := r.ReadBytes('\n')
		if halfLine != nil {
			*halfLine = len(line) > 0 && err != nil
		}
		if len(bytes.TrimSpace(line)) > 0 {
			var e entry
			if json.Unmarshal(line, &e) == nil && e.Number > 0 && e.Number <= largestNumber {
				e.place = place{number: e.Number, offset: offset, length: len(line)}
				good(e)
			} else {
				bad()
			}
		}
		offset += int64(len(line))
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// has says whether the log has an entry.
func (l *auditLog) has(it func(entry) bool) (found bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err = l.read(func(e entry) { found = found || it(e) }, func() {}, nil)
	return found, err
}

// newest returns the last number, and a channel that closes when it changes.
func (l *auditLog) newest() (int64, <-chan struct{}, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.added == nil {
		l.added = make(chan struct{})
	}
	err := l.openLocked()
	return l.last, l.added, err
}
