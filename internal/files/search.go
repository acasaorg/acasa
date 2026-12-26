package files

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// Search limits protect worker memory, file descriptors, and response time on
// huge or adversarial directory trees.
var ( // smaller in tests
	defaultSearchLimit = 200
	maxSearchLimit     = 1000
	maxSearchVisited   = 100_000
	maxSearchDepth     = 64
	searchTimeout      = 5 * time.Second
)

const maxSearchQueryBytes = 256

// SearchResult is one matching file or folder found under a Tree.
type SearchResult struct {
	Path    string
	Name    string
	Damaged bool
	Kind    Kind
	Link    bool
	Size    int64
	Changed time.Time
}

type dirID struct {
	dev uint64
	ino uint64
}

// Search walks folder without following symlinks and returns up to limit
// entries whose name contains query (case-insensitive, NFC-normalized). When
// limit is reached, which limit matches are returned depends on filesystem
// ReadDir order, then sorted by Path. Unreadable subfolders and .acasa-*
// entries are silently skipped; bind-mount cycles, deep trees, entry counts,
// and wall-clock time are all bounded so a search always ends.
func (t *Tree) Search(ctx context.Context, folder, query string, limit int) (results []SearchResult, more bool, err error) {
	startRel, err := clean(folder)
	if err != nil {
		return nil, false, err
	}
	needle, err := cleanQuery(query)
	if err != nil {
		return nil, false, err
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	select {
	case t.searches <- struct{}{}:
		defer func() { <-t.searches }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}

	// Open start folder once and reuse its canonical path from where().
	startDir, canonStart, err := t.folderWhere(startRel)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = startDir.Close() }()

	var startSt unix.Stat_t
	if err := unix.Fstat(int(startDir.Fd()), &startSt); err != nil {
		return nil, false, translate(err)
	}

	w := &searchWalker{
		ctx:      ctx,
		needle:   needle,
		limit:    limit,
		deadline: time.Now().Add(searchTimeout),
		seenDirs: map[dirID]struct{}{{dev: startSt.Dev, ino: startSt.Ino}: {}},
		results:  []SearchResult{},
	}
	if err := w.walk(startDir, canonStart, 0); err != nil {
		return nil, false, err
	}
	slices.SortFunc(w.results, func(a, b SearchResult) int {
		return strings.Compare(a.Path, b.Path)
	})
	return w.results, w.more, nil
}

type searchWalker struct {
	ctx      context.Context
	needle   string
	limit    int
	deadline time.Time
	visited  int
	seenDirs map[dirID]struct{}
	results  []SearchResult
	more     bool // at least one branch or result was truncated
	stop     bool // halt the whole walk (limit, visited cap, or deadline hit)
}

func (w *searchWalker) walk(dir *os.File, rel string, depth int) error {
	if err := w.ctx.Err(); err != nil {
		return err
	}
	if w.stop {
		return nil
	}
	if time.Now().After(w.deadline) {
		w.more = true
		w.stop = true
		return nil
	}

	var subdirs []string
	for {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if w.stop {
			return nil
		}
		if time.Now().After(w.deadline) {
			w.more = true
			w.stop = true
			return nil
		}
		batch := min(512, maxSearchVisited-w.visited+1)
		if batch <= 0 {
			w.more = true
			w.stop = true
			return nil
		}
		entries, err := dir.ReadDir(batch)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if depth == 0 {
				return translate(err)
			}
			// Ignore transient permission/removal errors on nested directories.
			return nil
		}

		for _, d := range entries {
			if w.visited++; w.visited > maxSearchVisited {
				w.more = true
				w.stop = true
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ours) {
				continue
			}

			var fullPath string
			if rel == "." {
				fullPath = name
			} else {
				fullPath = path.Join(rel, name)
			}

			// In Go's io/fs, os.ReadDir already resolves DT_UNKNOWN via lstatat;
			// d.Type() == 0 means DT_REG (regular file), never DT_UNKNOWN.
			isLink := d.Type() == fs.ModeSymlink
			isDir := d.Type() == fs.ModeDir

			if matchName(name, w.needle) {
				if len(w.results) >= w.limit {
					w.more = true
					w.stop = true
					return nil
				}
				if err := w.ctx.Err(); err != nil {
					return err
				}
				var st unix.Stat_t
				if statErr := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); statErr != nil {
					if errors.Is(statErr, unix.ENOENT) {
						continue // deleted concurrently
					}
					w.results = append(w.results, SearchResult{
						Path:    fullPath,
						Name:    name,
						Damaged: !utf8.ValidString(fullPath),
						Kind:    Other,
						Link:    isLink,
					})
				} else {
					resLink := st.Mode&unix.S_IFMT == unix.S_IFLNK
					resKind := Other
					var resSize int64
					if !resLink {
						switch st.Mode & unix.S_IFMT {
						case unix.S_IFDIR:
							resKind = Folder
						case unix.S_IFREG:
							resKind = File
							resSize = st.Size
						}
					}
					w.results = append(w.results, SearchResult{
						Path:    fullPath,
						Name:    name,
						Damaged: !utf8.ValidString(fullPath),
						Kind:    resKind,
						Link:    resLink,
						Size:    resSize,
						Changed: time.Unix(st.Mtim.Unix()),
					})
				}
			}

			// Never follow symlinks when recursing; only descend into real directories.
			if isDir && !isLink {
				if depth+1 >= maxSearchDepth {
					// Truncate only this deep branch; keep searching sibling folders.
					w.more = true
					continue
				}
				subdirs = append(subdirs, name)
			}
		}
	}

	for _, sub := range subdirs {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		if w.stop {
			return nil
		}
		if time.Now().After(w.deadline) {
			w.more = true
			w.stop = true
			return nil
		}
		child, err := openFolder(dir, sub)
		if err != nil {
			// Skip directories this person cannot read or that disappeared concurrently.
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstat(int(child.Fd()), &st); err != nil {
			_ = child.Close()
			continue
		}
		id := dirID{dev: st.Dev, ino: st.Ino}
		if _, seen := w.seenDirs[id]; seen {
			_ = child.Close()
			continue
		}
		w.seenDirs[id] = struct{}{}

		childRel := sub
		if rel != "." {
			childRel = path.Join(rel, sub)
		}
		walkErr := w.walk(child, childRel, depth+1)
		_ = child.Close()
		if walkErr != nil {
			return walkErr
		}
	}
	return nil
}

func matchName(name, needle string) bool {
	if !utf8.ValidString(name) {
		return strings.Contains(strings.ToLower(name), needle)
	}
	return strings.Contains(strings.ToLower(norm.NFC.String(name)), needle)
}

func cleanQuery(raw string) (string, error) {
	if len(raw) > maxSearchQueryBytes {
		return "", ErrBadName
	}
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, utf8.RuneError) || strings.ContainsFunc(raw, unicode.IsControl) {
		return "", ErrBadName
	}
	q := strings.TrimSpace(raw)
	if q == "" {
		return "", ErrBadName
	}
	return strings.ToLower(norm.NFC.String(q)), nil
}
