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
	file     *os.File
	last     int64
	halfLine bool // the file ends in the middle of a line

	usedCodes map[string]bool // the IDs of all setup codes that claimed the server
}

func openAuditLog(dir string) (*auditLog, error) {
	path := filepath.Join(dir, auditFile)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // our own folder
	if err != nil {
		return nil, err
	}
	l := &auditLog{path: path, file: f, usedCodes: map[string]bool{}}
	err = l.read(func(e entry) {
		l.last = max(l.last, e.Number)
		if e.Action == actionClaim && e.Result == resultDone {
			l.usedCodes[e.Details[detailSetup]] = true
		}
	}, func() {}, &l.halfLine)
	if err := errors.Join(err, syncFolder(dir)); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return l, nil
}

// add writes an entry and returns its number once it is on the disk.
func (l *auditLog) add(e entry) (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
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
	return e.Number, l.file.Sync()
}

// list returns the entries after a number, oldest first, and how many lines of
// the whole log can't be read.
func (l *auditLog) list(after int64, limit int) (entries []entry, damaged int, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	err = l.read(func(e entry) {
		if e.Number > after && len(entries) < limit {
			entries = append(entries, e)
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
