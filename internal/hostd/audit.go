package hostd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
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
}

// auditLog only ever grows.
type auditLog struct {
	mu       sync.Mutex
	path     string
	file     *os.File // nil when it can't be opened. Every add tries again
	last     int64
	halfLine bool          // the file ends in the middle of a line
	failed   bool          // the last add didn't work
	added    chan struct{} // closed when there is a new entry
}

func newAuditLog(path string) *auditLog { return &auditLog{path: path, added: make(chan struct{})} }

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
	err = l.read(func(e entry) { l.last = max(l.last, e.Number) }, func() {}, &l.halfLine)
	if err := errors.Join(err, syncFolder(filepath.Dir(l.path))); err != nil {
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
	l.halfLine = true // until all of it is written
	if _, err := l.file.Write(line); err != nil {
		return 0, err
	}
	l.halfLine = false
	l.last = e.Number // also when the flush fails, because the line may be there
	close(l.added)
	l.added = make(chan struct{})
	return e.Number, l.file.Sync()
}

// newest returns the last number, and a channel that closes when it changes.
func (l *auditLog) newest() (int64, <-chan struct{}, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err := l.openLocked()
	return l.last, l.added, err
}

// list returns the entries after a number, oldest first, and how many lines of
// the whole log can't be read. With before, it returns the last ones that are
// older than that, and otherwise the first ones.
func (l *auditLog) list(after, before int64, limit int) (entries []entry, damaged int, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err = l.read(func(e entry) {
		switch {
		case e.Number <= after || before > 0 && e.Number >= before:
		case len(entries) < limit:
			entries = append(entries, e)
		case before > 0:
			entries = append(entries[1:], e)
		}
	}, func() { damaged++ }, nil)
	return entries, damaged, err
}

func (l *auditLog) read(good func(entry), bad func(), halfLine *bool) error {
	f, err := os.Open(l.path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	for r := bufio.NewReader(f); ; {
		line, err := r.ReadBytes('\n')
		if halfLine != nil {
			*halfLine = len(line) > 0 && err != nil
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var e entry
			if json.Unmarshal(line, &e) == nil && e.Number > 0 {
				good(e)
			} else {
				bad()
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
