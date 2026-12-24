package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// TrashRetention is how long deleted files stay in the per-subvolume trash.
const (
	TrashRetention   = 30 * 24 * time.Hour
	maxMetaFileBytes = 64 << 10
)

var trashIDRe = regexp.MustCompile(`^[0-9a-f]{24}$`)

// Entry describes one file or directory visible to the user.
type Entry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	IsDir   bool      `json:"is_dir"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// TrashEntry records one trashed item in <root>/.acasa-trash/<uid>.
type TrashEntry struct {
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	OriginalPath string    `json:"original_path"`
	IsDir        bool      `json:"is_dir"`
	Size         int64     `json:"size"`
	DeletedAt    time.Time `json:"deleted_at"`
}

// Store performs all user file operations confined strictly inside an os.Root.
type Store struct {
	root *os.Root
	uid  int
	now  func() time.Time
}

// Open opens rootPath with os.OpenRoot so every path operation is confined to
// that directory tree by the kernel.
func Open(rootPath string) (*Store, error) {
	r, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	return &Store{root: r, uid: os.Getuid(), now: time.Now}, nil
}

// Close closes the underlying os.Root.
func (s *Store) Close() error { return s.root.Close() }

// Root exposes the underlying os.Root for UploadManager and tests.
func (s *Store) Root() *os.Root { return s.root }

// List returns entries in relDir, directories first then alphabetically,
// hiding acasa's internal staging and trash directories.
func (s *Store) List(relDir string) ([]Entry, error) {
	dir, err := cleanRel(relDir)
	if err != nil {
		return nil, err
	}
	if dir != "." && isInternalRootPath(dir) {
		return nil, ErrInvalidPath
	}
	f, err := openDirRoot(s.root, dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	dirEntries, err := f.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]Entry, 0, len(dirEntries))
	for _, de := range dirEntries {
		name := de.Name()
		if dir == "." && isInternalName(name) {
			continue
		}
		info, err := de.Info()
		if err != nil {
			continue
		}
		relPath := name
		if dir != "." {
			relPath = path.Join(dir, name)
		}
		size := info.Size()
		if info.IsDir() {
			size = 0
		}
		out = append(out, Entry{
			Name:    name,
			Path:    relPath,
			IsDir:   info.IsDir(),
			Size:    size,
			ModTime: info.ModTime().UTC(),
		})
	}
	slices.SortFunc(out, func(a, b Entry) int {
		if a.IsDir != b.IsDir {
			if a.IsDir {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

// Search walks the root safely through os.Root.FS() and returns up to limit
// entries whose name contains query (case-insensitive).
func (s *Store) Search(ctx context.Context, query string, limit int) ([]Entry, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return []Entry{}, nil
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []Entry
	err := fs.WalkDir(s.root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			if p == "." {
				return err
			}
			return nil // skip unreadable subfolders without aborting search
		}
		if p == "." {
			return nil
		}
		if !strings.Contains(p, "/") && isInternalName(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if strings.Contains(strings.ToLower(d.Name()), q) {
			if info, ierr := d.Info(); ierr == nil {
				size := info.Size()
				if info.IsDir() {
					size = 0
				}
				out = append(out, Entry{
					Name:    d.Name(),
					Path:    p,
					IsDir:   info.IsDir(),
					Size:    size,
					ModTime: info.ModTime().UTC(),
				})
				if len(out) >= limit {
					return fs.SkipAll
				}
			}
		}
		return nil
	})
	if err != nil && !errors.Is(err, fs.SkipAll) {
		return nil, err
	}
	if out == nil {
		out = []Entry{}
	}
	return out, nil
}

// OpenDownload opens relPath through os.Root for HTTP Range streaming and
// verifies it is a regular file (using O_NONBLOCK so FIFOs cannot hang).
func (s *Store) OpenDownload(relPath string) (*os.File, fs.FileInfo, error) {
	cleaned, err := cleanRel(relPath)
	if err != nil {
		return nil, nil, err
	}
	if cleaned == "." || isInternalRootPath(cleaned) {
		return nil, nil, ErrInvalidPath
	}
	f, err := s.root.OpenFile(cleaned, os.O_RDONLY|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, ErrNotRegular
	}
	return f, st, nil
}

// Mkdir creates a new directory at relPath inside os.Root and flushes its parent.
func (s *Store) Mkdir(relPath string) error {
	parent, name, err := splitParentAndName(relPath)
	if err != nil {
		return err
	}
	cleaned := name
	if parent != "." {
		cleaned = path.Join(parent, name)
	}
	if isInternalRootPath(cleaned) {
		return ErrInvalidPath
	}
	if err := s.root.Mkdir(cleaned, 0o750); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return ErrExists
		}
		return err
	}
	return syncRootDir(s.root, parent)
}

// Move moves srcRel to dstRel without overwriting an existing destination.
// If the move crosses a Btrfs subvolume boundary (EXDEV), it falls back to
// CopyVerifyMove.
func (s *Store) Move(ctx context.Context, srcRel, dstRel string, onProgress func(copied, total int64)) error {
	srcDir, srcName, err := splitParentAndName(srcRel)
	if err != nil {
		return err
	}
	dstDir, dstName, err := splitParentAndName(dstRel)
	if err != nil {
		return err
	}
	if isInternalRootPath(srcRel) || isInternalRootPath(dstRel) {
		return ErrInvalidPath
	}
	err = MoveNoReplace(s.root, srcDir, srcName, s.root, dstDir, dstName)
	if errors.Is(err, ErrCrossDevice) {
		return CopyVerifyMove(ctx, s.root, srcRel, s.root, dstRel, onProgress)
	}
	return err
}

// openTrashDir opens <root>/.acasa-trash/<uid> without following symlinks and
// verifies that both directories are real directories on the same device as
// root, and that <uid> is owned by s.uid with strict mode 0700.
func (s *Store) openTrashDir(create bool) (*os.File, error) {
	rootDir, err := openDirRoot(s.root, ".")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rootDir.Close() }()

	rootStat, err := fstatFile(rootDir)
	if err != nil {
		return nil, err
	}

	parentFD, err := openDirAtNoFollow(rootDir, trashParentDir)
	if errors.Is(err, unix.ENOENT) && create {
		if merr := s.root.Mkdir(trashParentDir, 0o755); merr != nil && !errors.Is(merr, fs.ErrExist) {
			return nil, merr
		}
		parentFD, err = openDirAtNoFollow(rootDir, trashParentDir)
	}
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fs.ErrNotExist
		}
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	defer func() { _ = unix.Close(parentFD) }()

	var parentStat unix.Stat_t
	if err := unix.Fstat(parentFD, &parentStat); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	if parentStat.Mode&unix.S_IFMT != unix.S_IFDIR || parentStat.Dev != rootStat.Dev {
		return nil, fmt.Errorf("%w: %s failed dir/device check", ErrStagingUntrusted, trashParentDir)
	}

	userDirName := strconv.Itoa(s.uid)
	userFD, err := unix.Openat(parentFD, userDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) && create {
		if merr := unix.Mkdirat(parentFD, userDirName, 0o700); merr != nil && !errors.Is(merr, unix.EEXIST) {
			return nil, merr
		}
		userFD, err = unix.Openat(parentFD, userDirName, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	}
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, fs.ErrNotExist
		}
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}

	var userStat unix.Stat_t
	if err := unix.Fstat(userFD, &userStat); err != nil {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: %w", ErrStagingUntrusted, err)
	}
	if userStat.Mode&unix.S_IFMT != unix.S_IFDIR || userStat.Dev != rootStat.Dev {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: user trash dir failed dir/device check", ErrStagingUntrusted)
	}
	if int(userStat.Uid) != s.uid || userStat.Mode&0o7777 != 0o700 {
		_ = unix.Close(userFD)
		return nil, fmt.Errorf("%w: user trash dir uid=%d mode=%#o", ErrStagingUntrusted, userStat.Uid, userStat.Mode&0o7777)
	}
	return os.NewFile(uintptr(userFD), path.Join(trashParentDir, userDirName)), nil
}

// Trash moves relPath into the same-subvolume per-user trash folder with a
// metadata sidecar recording its original path and deletion time. The sidecar
// is flushed before the move, and removed if the move fails, so a failure never
// orphans a user's file inside trash.
func (s *Store) Trash(relPath string) (TrashEntry, error) {
	srcDir, srcName, err := splitParentAndName(relPath)
	if err != nil {
		return TrashEntry{}, err
	}
	cleaned := srcName
	if srcDir != "." {
		cleaned = path.Join(srcDir, srcName)
	}
	if isInternalRootPath(cleaned) {
		return TrashEntry{}, ErrInvalidPath
	}
	st, err := s.root.Lstat(cleaned)
	if err != nil {
		return TrashEntry{}, err
	}
	trashDir, err := s.openTrashDir(true)
	if err != nil {
		return TrashEntry{}, err
	}
	defer func() { _ = trashDir.Close() }()

	srcDirFile, err := openDirRoot(s.root, srcDir)
	if err != nil {
		return TrashEntry{}, err
	}
	defer func() { _ = srcDirFile.Close() }()

	id := randomHex(12)
	entry := TrashEntry{
		ID:           id,
		Name:         srcName,
		OriginalPath: cleaned,
		IsDir:        st.IsDir(),
		Size:         st.Size(),
		DeletedAt:    s.now().UTC(),
	}
	if entry.IsDir {
		entry.Size = 0
	}
	metaData, err := json.Marshal(entry)
	if err != nil {
		return TrashEntry{}, err
	}

	metaName := id + ".json"
	if err := writeAtFileSync(trashDir, metaName, metaData, 0o600); err != nil {
		return TrashEntry{}, err
	}
	if err := renameAt2FDs(srcDirFile, srcName, trashDir, id, unix.RENAME_NOREPLACE); err != nil {
		_ = unlinkAt(trashDir, metaName)
		return TrashEntry{}, err
	}
	if err := trashDir.Sync(); err != nil {
		return TrashEntry{}, err
	}
	if err := srcDirFile.Sync(); err != nil {
		return TrashEntry{}, err
	}
	return entry, nil
}

// ListTrash lists all valid trashed items for this user, newest first.
func (s *Store) ListTrash() ([]TrashEntry, error) {
	trashDir, err := s.openTrashDir(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return []TrashEntry{}, nil
		}
		return nil, err
	}
	defer func() { _ = trashDir.Close() }()

	return listTrashFromDir(trashDir)
}

func listTrashFromDir(trashDir *os.File) ([]TrashEntry, error) {
	entries, err := trashDir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]TrashEntry, 0)
	for _, de := range entries {
		name := de.Name()
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		id := strings.TrimSuffix(name, ".json")
		if !trashIDRe.MatchString(id) {
			continue
		}
		item, err := readTrashMeta(trashDir, id)
		if err != nil {
			continue
		}
		// Ensure the trashed payload itself is present (skips orphan sidecars).
		if _, err := fstatAtNoFollow(trashDir, id); err != nil {
			continue
		}
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b TrashEntry) int {
		if a.DeletedAt.Equal(b.DeletedAt) {
			return strings.Compare(a.ID, b.ID)
		}
		if a.DeletedAt.After(b.DeletedAt) {
			return -1
		}
		return 1
	})
	return out, nil
}

// Restore moves a trashed item back to its original path without overwriting
// an existing file (returns ErrExists if the original name is taken).
func (s *Store) Restore(id string) (string, error) {
	if !trashIDRe.MatchString(id) {
		return "", ErrTrashNotFound
	}
	trashDir, err := s.openTrashDir(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", ErrTrashNotFound
		}
		return "", err
	}
	defer func() { _ = trashDir.Close() }()

	entry, err := readTrashMeta(trashDir, id)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOENT) {
			return "", ErrTrashNotFound
		}
		return "", err
	}
	dstDir, dstName, err := splitParentAndName(entry.OriginalPath)
	if err != nil {
		return "", err
	}
	dstClean := dstName
	if dstDir != "." {
		dstClean = path.Join(dstDir, dstName)
	}
	if isInternalRootPath(dstClean) {
		return "", ErrInvalidPath
	}

	dstDirFile, err := openDirRoot(s.root, dstDir)
	if err != nil {
		return "", err
	}
	defer func() { _ = dstDirFile.Close() }()

	if err := renameAt2FDs(trashDir, id, dstDirFile, dstName, unix.RENAME_NOREPLACE); err != nil {
		return "", err
	}
	if err := dstDirFile.Sync(); err != nil {
		return "", err
	}
	_ = unlinkAt(trashDir, id+".json")
	_ = trashDir.Sync()
	return dstClean, nil
}

// PurgeExpired removes trashed entries older than TrashRetention (30 days)
// strictly through the verified trash directory file descriptor without
// following symlinks.
func (s *Store) PurgeExpired(now time.Time) (int, error) {
	trashDir, err := s.openTrashDir(false)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return 0, nil
		}
		return 0, err
	}
	defer func() { _ = trashDir.Close() }()

	items, err := listTrashFromDir(trashDir)
	if err != nil {
		return 0, err
	}
	cutoff := now.UTC().Add(-TrashRetention)
	purged := 0
	for _, item := range items {
		if !trashIDRe.MatchString(item.ID) {
			continue
		}
		if item.DeletedAt.After(cutoff) {
			continue
		}
		if err := removeAllAt(trashDir, item.ID); err != nil && !errors.Is(err, unix.ENOENT) {
			return purged, err
		}
		_ = unlinkAt(trashDir, item.ID+".json")
		purged++
	}
	if purged > 0 {
		_ = trashDir.Sync()
	}
	return purged, nil
}

func readTrashMeta(trashDir *os.File, id string) (TrashEntry, error) {
	if !trashIDRe.MatchString(id) {
		return TrashEntry{}, ErrTrashNotFound
	}
	fd, err := openAtFile(trashDir, id+".json", unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return TrashEntry{}, err
	}
	f := os.NewFile(uintptr(fd), id+".json")
	defer func() { _ = f.Close() }()

	st, err := fstatFile(f)
	if err != nil {
		return TrashEntry{}, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFREG || st.Size > maxMetaFileBytes {
		return TrashEntry{}, ErrInvalidPath
	}
	data, err := io.ReadAll(io.LimitReader(f, maxMetaFileBytes+1))
	if err != nil {
		return TrashEntry{}, err
	}
	var item TrashEntry
	if err := json.Unmarshal(data, &item); err != nil {
		return TrashEntry{}, err
	}
	if item.ID != id {
		return TrashEntry{}, ErrInvalidPath
	}
	return item, nil
}

func writeAtFileSync(dir *os.File, name string, data []byte, mode uint32) error {
	fd, err := openAtFile(dir, name, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, mode)
	if err != nil {
		if isNoSpace(err) {
			return ErrNoSpace
		}
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = unlinkAt(dir, name)
		if isNoSpace(err) {
			return ErrNoSpace
		}
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = unlinkAt(dir, name)
		if isNoSpace(err) {
			return ErrNoSpace
		}
		return err
	}
	if err := f.Close(); err != nil {
		_ = unlinkAt(dir, name)
		return err
	}
	return nil
}

// removeAllAt removes a single child entry (file, symlink, or directory tree)
// relative to dirFD without ever following symlinks.
func removeAllAt(parent *os.File, name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	st, err := fstatAtNoFollow(parent, name)
	if err != nil {
		return err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		return unlinkAt(parent, name)
	}
	childFD, err := openDirAtNoFollow(parent, name)
	if err != nil {
		return err
	}
	child := os.NewFile(uintptr(childFD), name)
	entries, rerr := child.ReadDir(-1)
	if rerr != nil {
		_ = child.Close()
		return rerr
	}
	for _, de := range entries {
		if err := removeAllAt(child, de.Name()); err != nil && !errors.Is(err, unix.ENOENT) {
			_ = child.Close()
			return err
		}
	}
	if err := child.Close(); err != nil {
		return err
	}
	return unlinkAtFlags(parent, name, unix.AT_REMOVEDIR)
}

func isInternalRootPath(rel string) bool {
	cleaned, err := cleanRel(rel)
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(cleaned, "/")
	return isInternalName(first)
}
