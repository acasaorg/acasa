package files

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

const (
	// TrashRetention is how long trashed items are kept at least before automatic purge.
	TrashRetention = 30 * 24 * time.Hour

	trashDirName   = ours + "trash"
	maxDeleteDepth = 128
)

// maxTrashMetaSize is far above what the longest path that Linux opens at once needs. Smaller in a test.
var maxTrashMetaSize int64 = 64 << 10

// TrashItem describes one item currently held in a person's per-subvolume trash.
type TrashItem struct {
	ID           string
	Subvolume    string
	OriginalPath string
	Name         string
	Kind         Kind
	Size         int64
	TrashedAt    time.Time
	ExpiresAt    time.Time
	// Deleting is set when its deletion has started. Parts of it may be gone.
	Deleting bool
}

type trashMeta struct {
	ID           string `json:"id"`
	OriginalPath string `json:"original_path"`
	Name         string `json:"name"`
	Kind         Kind   `json:"kind"`
	Size         int64  `json:"size"`
	TrashedMs    int64  `json:"trashed_unix_ms"`
	ExpiresMs    int64  `json:"expires_unix_ms"`
}

// Trash moves a file, folder, or symlink into this person's private
// .acasa-trash/<uid> folder on the same subvolume, writing and flushing
// metadata first so a power cut never leaves an unrecoverable payload.
// Nested mountpoints / Btrfs subvolumes are refused (ErrOtherDisk).
func (t *Tree) Trash(ctx context.Context, target string) (TrashItem, error) {
	parent, name, err := t.parent(target)
	if err != nil {
		return TrashItem{}, err
	}
	defer func() { _ = parent.Close() }()

	parentRel, err := t.where(parent)
	if err != nil {
		return TrashItem{}, err
	}

	var parentSt, itemSt unix.Stat_t
	if err := unix.Fstat(int(parent.Fd()), &parentSt); err != nil {
		return TrashItem{}, translate(err)
	}
	if err := unix.Fstatat(int(parent.Fd()), name, &itemSt, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return TrashItem{}, translate(err)
	}
	// Refuse trashing a nested mountpoint or Btrfs subvolume root (C3).
	if itemSt.Dev != parentSt.Dev {
		return TrashItem{}, ErrOtherDisk
	}
	itemKind := kindFromMode(itemSt.Mode)
	var itemSize int64
	if itemKind == File {
		itemSize = itemSt.Size
	}

	subvolRel, subvolDir, subvolDev, err := t.subvolumeRoot(parent)
	if err != nil {
		return TrashItem{}, err
	}
	defer func() { _ = subvolDir.Close() }()

	// Serialize trash metadata/orphan mutations on this Tree (C4).
	t.trashMu.Lock()
	defer t.trashMu.Unlock()
	if err := ctx.Err(); err != nil {
		return TrashItem{}, err // nobody waits for it anymore, so nothing should move
	}

	uidDir, err := openTrashDir(subvolDir, subvolDev, true)
	if err != nil {
		return TrashItem{}, err
	}
	defer func() { _ = uidDir.Close() }()

	origPath := name
	if parentRel != "." {
		origPath = parentRel + "/" + name
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	expires := now.Add(TrashRetention)
	id := rand.Text()
	meta := trashMeta{
		ID:           id,
		OriginalPath: origPath,
		Name:         name,
		Kind:         itemKind,
		Size:         itemSize,
		TrashedMs:    now.UnixMilli(),
		ExpiresMs:    expires.UnixMilli(),
	}
	metaName := id + ".json"
	itemName := id + ".item"

	if err := writeTrashMeta(uidDir, metaName, meta); err != nil {
		return TrashItem{}, translate(err)
	}
	if err := flush(uidDir); err != nil {
		_ = unix.Unlinkat(int(uidDir.Fd()), metaName, 0)
		return TrashItem{}, translate(err)
	}

	if err := unix.Renameat2(int(parent.Fd()), name, int(uidDir.Fd()), itemName, unix.RENAME_NOREPLACE); err != nil {
		_ = unix.Unlinkat(int(uidDir.Fd()), metaName, 0)
		_ = flush(uidDir)
		return TrashItem{}, translate(err)
	}
	// Post-mutation flush returns raw error (not translate) per files.md refusal invariant (I4).
	if err := errors.Join(flush(uidDir), flush(parent)); err != nil {
		return TrashItem{}, err
	}

	return TrashItem{
		ID:           id,
		Subvolume:    displaySubvol(subvolRel),
		OriginalPath: origPath,
		Name:         name,
		Kind:         itemKind,
		Size:         itemSize,
		TrashedAt:    now,
		ExpiresAt:    expires,
	}, nil
}

// ListTrash returns items in this person's verified trash folder for the
// subvolume containing subvolPath ("" means the top folder's subvolume).
// more is true if the folder holds more entries than maxEntries.
func (t *Tree) ListTrash(ctx context.Context, subvolPath string) (items []TrashItem, more bool, err error) {
	cleaned, err := cleanSubvol(subvolPath)
	if err != nil {
		return nil, false, err
	}
	select {
	case t.lists <- struct{}{}:
		defer func() { <-t.lists }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}

	dir, err := t.folder(cleaned)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = dir.Close() }()

	subvolRel, subvolDir, subvolDev, err := t.subvolumeRoot(dir)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = subvolDir.Close() }()

	uidDir, err := openTrashDir(subvolDir, subvolDev, false)
	if errors.Is(err, ErrNotFound) {
		return []TrashItem{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = uidDir.Close() }()

	subvolOut := displaySubvol(subvolRel)
	items = []TrashItem{}
	for seen := 0; ; {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		entries, err := uidDir.ReadDir(min(1000, maxEntries-seen+1))
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, translate(err)
		}
		for _, d := range entries {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if seen++; seen > maxEntries {
				more = true
				goto done
			}
			id, ok := strings.CutSuffix(d.Name(), ".json")
			if !ok || !validTrashID(id) {
				continue
			}
			// Only expose entries whose payload actually moved into trash.
			deleting := false
			if there, err := exists(uidDir, id+".item"); err != nil {
				continue
			} else if !there {
				if deleting, err = exists(uidDir, id+goneSuffix); err != nil || !deleting {
					continue
				}
			}
			meta, err := readTrashMeta(uidDir, id)
			if err != nil {
				continue
			}
			items = append(items, TrashItem{
				ID:           meta.ID,
				Subvolume:    subvolOut,
				OriginalPath: meta.OriginalPath,
				Name:         meta.Name,
				Kind:         meta.Kind,
				Size:         meta.Size,
				TrashedAt:    time.UnixMilli(meta.TrashedMs).UTC(),
				ExpiresAt:    time.UnixMilli(meta.ExpiresMs).UTC(),
				Deleting:     deleting,
			})
		}
	}
done:
	slices.SortFunc(items, func(a, b TrashItem) int {
		if c := b.TrashedAt.Compare(a.TrashedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return items, more, nil
}

// Restore moves a trashed item back to its original path (or to overridePath if
// non-empty) using RENAME_NOREPLACE so it never overwrites an existing file.
// Refuses if any parent component of the destination was swapped for a symlink.
// An item whose deletion has started only comes back when rest is set: its
// owner then knows that parts are missing. They can belong to somebody else,
// which is one reason why a deletion stops.
func (t *Tree) Restore(ctx context.Context, subvolPath, id, overridePath string, rest bool) error {
	if !validTrashID(id) {
		return ErrBadName
	}
	cleaned, err := cleanSubvol(subvolPath)
	if err != nil {
		return err
	}
	dir, err := t.folder(cleaned)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	_, subvolDir, subvolDev, err := t.subvolumeRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = subvolDir.Close() }()

	if rest { // a deletion that still runs would go on in the restored folder
		select {
		case t.trashOps <- struct{}{}:
			defer func() { <-t.trashOps }()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	t.trashMu.Lock()
	defer t.trashMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}

	uidDir, err := openTrashDir(subvolDir, subvolDev, false)
	if err != nil {
		return err
	}
	defer func() { _ = uidDir.Close() }()

	meta, err := readTrashMeta(uidDir, id)
	if err != nil {
		return err
	}

	destPath := overridePath
	if destPath == "" {
		destPath = meta.OriginalPath
	}
	cleanedDest, err := clean(destPath)
	if err != nil || cleanedDest == "." {
		return ErrBadName
	}
	destParent, destName, err := t.parent(destPath)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrParentNotFound
		}
		return err
	}
	defer func() { _ = destParent.Close() }()

	// Only enforce newName (no control chars) on user-chosen override names (I5).
	if overridePath != "" {
		if err := newName(destName); err != nil {
			return err
		}
	}

	// C6: Refuse silent symlink redirection in parent path components.
	realParentRel, err := t.where(destParent)
	if err != nil {
		return err
	}
	if realParentRel != path.Dir(cleanedDest) {
		return ErrOutside
	}

	itemName := id + ".item"
	if deleting, err := exists(uidDir, id+goneSuffix); err != nil {
		return translate(err)
	} else if deleting {
		if !rest {
			return ErrPartlyDeleted
		}
		itemName = id + goneSuffix
	}
	metaName := id + ".json"
	if err := unix.Renameat2(int(uidDir.Fd()), itemName, int(destParent.Fd()), destName, unix.RENAME_NOREPLACE); err != nil {
		return translate(err)
	}
	if err := errors.Join(flush(destParent), flush(uidDir)); err != nil {
		return err // post-mutation flush returns raw error (I4)
	}
	_ = unix.Unlinkat(int(uidDir.Fd()), metaName, 0)
	return flush(uidDir)
}

// DeleteTrash permanently removes one item from this person's trash using
// iterative fd-relative O_NOFOLLOW traversal so symlinks inside trashed
// folders are unlinked without ever following them.
func (t *Tree) DeleteTrash(ctx context.Context, subvolPath, id string) error {
	if !validTrashID(id) {
		return ErrBadName
	}
	cleaned, err := cleanSubvol(subvolPath)
	if err != nil {
		return err
	}
	select {
	case t.trashOps <- struct{}{}:
		defer func() { <-t.trashOps }()
	case <-ctx.Done():
		return ctx.Err()
	}

	dir, err := t.folder(cleaned)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()

	_, subvolDir, subvolDev, err := t.subvolumeRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = subvolDir.Close() }()

	uidDir, err := openTrashDir(subvolDir, subvolDev, false)
	if err != nil {
		return err
	}
	defer func() { _ = uidDir.Close() }()

	described, err := exists(uidDir, id+".json")
	if err != nil {
		return translate(err)
	}
	found, err := t.deleteItem(ctx, uidDir, id, subvolDev)
	if err != nil {
		return err
	}
	if !found && !described {
		return ErrNotFound
	}
	return flush(uidDir)
}

// deleteItem deletes one item for good, or what an earlier try has left of it.
func (t *Tree) deleteItem(ctx context.Context, uidDir *os.File, id string, subvolDev uint64) (found bool, err error) {
	name, err := t.mark(uidDir, id)
	if err != nil {
		return false, translate(err)
	}
	if name != "" {
		if err := removeAt(ctx, uidDir, name, subvolDev); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return true, err
			}
			return true, translate(err)
		}
	}
	// Only now, because a description without an item can go, but not the other way around.
	if err := unix.Unlinkat(int(uidDir.Fd()), id+".json", 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return true, translate(err)
	}
	return name != "", nil
}

// goneSuffix ends the name of an item whose deletion has started.
const goneSuffix = ".gone"

// mark gives an item another name before its first part is deleted. After an
// interruption, nobody can then restore half a folder and believe that all is
// well. It returns the name that is there now, or none.
func (t *Tree) mark(uidDir *os.File, id string) (string, error) {
	t.trashMu.Lock()
	defer t.trashMu.Unlock()
	err := unix.Renameat2(int(uidDir.Fd()), id+".item", int(uidDir.Fd()), id+goneSuffix, unix.RENAME_NOREPLACE)
	switch {
	case err == nil:
		return id + goneSuffix, flush(uidDir)
	case errors.Is(err, unix.ENOSPC), errors.Is(err, unix.EDQUOT):
		return id + ".item", nil // the disk is so full that not even the name fits, so deleting comes first
	case !errors.Is(err, unix.ENOENT):
		return "", err
	}
	if marked, err := exists(uidDir, id+goneSuffix); err != nil || !marked {
		return "", err
	}
	return id + goneSuffix, nil
}

func exists(dir *os.File, name string) (bool, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return false, nil
	}
	return err == nil, err
}

// PurgeExpiredTrash permanently removes what has been in this person's trash
// for at least 30 days, and descriptions without an item. It never trusts the
// clock alone, see sighting, so it only works when it is called every day. One
// undeletable item does not block purging other expired items.
func (t *Tree) PurgeExpiredTrash(ctx context.Context, subvolPath string, now time.Time) (int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cleaned, err := cleanSubvol(subvolPath)
	if err != nil {
		return 0, err
	}
	select {
	case t.trashOps <- struct{}{}:
		defer func() { <-t.trashOps }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}

	dir, err := t.folder(cleaned)
	if err != nil {
		return 0, err
	}
	defer func() { _ = dir.Close() }()

	_, subvolDir, subvolDev, err := t.subvolumeRoot(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = subvolDir.Close() }()

	uidDir, err := openTrashDir(subvolDir, subvolDev, false)
	if errors.Is(err, ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = uidDir.Close() }()

	// C2: Snapshot candidate IDs BEFORE unlinking anything from uidDir!
	var ids, gone []string // gone: their deletion was cut off
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		entries, readErr := uidDir.ReadDir(1000)
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return 0, translate(readErr)
		}
		for _, d := range entries {
			if id, ok := strings.CutSuffix(d.Name(), ".json"); ok && validTrashID(id) {
				ids = append(ids, id)
			}
			if id, ok := strings.CutSuffix(d.Name(), goneSuffix); ok && validTrashID(id) {
				gone = append(gone, id)
			}
		}
	}

	before := readSightings(uidDir)
	seen := make(map[string]sighting, len(ids))
	for _, id := range ids {
		seen[id] = before[id].again(now)
	}
	removed := 0
	var errs []error
	if err := writeSightings(uidDir, seen); err != nil {
		errs = append(errs, translate(err)) // on a full disk, deleting is what helps
	}
	remove := func(id string) error {
		found, err := t.deleteItem(ctx, uidDir, id, subvolDev)
		if ctx.Err() != nil {
			_ = flush(uidDir)
			return ctx.Err()
		}
		if err != nil {
			// C3: Keep purging remaining expired items even if one item fails!
			errs = append(errs, err)
		} else if found {
			removed++
		}
		return nil
	}
	for _, id := range gone {
		if err := remove(id); err != nil {
			return removed, err
		}
	}
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		there, err := exists(uidDir, id+".item")
		if err != nil {
			errs = append(errs, translate(err))
			continue
		}
		if !there {
			if seen[id].Days >= orphanDays {
				t.removeOrphan(uidDir, id)
			}
			continue
		}
		meta, err := readTrashMeta(uidDir, id)
		if err != nil {
			continue
		}
		if seen[id].Days < trashDays || now.Before(time.UnixMilli(meta.ExpiresMs)) {
			continue
		}
		if err := remove(id); err != nil {
			return removed, err
		}
	}
	if err := ctx.Err(); err != nil {
		_ = flush(uidDir)
		return removed, err
	}
	if err := flush(uidDir); err != nil {
		errs = append(errs, err)
	}
	return removed, errors.Join(errs...)
}

// removeOrphan removes a description whose item never came, or was restored.
func (t *Tree) removeOrphan(uidDir *os.File, id string) {
	t.trashMu.Lock()
	defer t.trashMu.Unlock()
	for _, end := range []string{".item", goneSuffix} {
		if there, err := exists(uidDir, id+end); there || err != nil {
			return
		}
	}
	_ = unix.Unlinkat(int(uidDir.Fd()), id+".json", 0)
}

// subvolumeRoot walks up from dir via fd-relative openat("..") (zero path
// TOCTOU, I1) while st_dev matches dir's st_dev and stops at t.root's (dev, ino).
func (t *Tree) subvolumeRoot(dir *os.File) (string, *os.File, uint64, error) {
	top, err := t.root.Open(".")
	if err != nil {
		return "", nil, 0, translate(err)
	}
	defer func() { _ = top.Close() }()

	var topSt, curSt unix.Stat_t
	if err := unix.Fstat(int(top.Fd()), &topSt); err != nil {
		return "", nil, 0, translate(err)
	}
	if err := unix.Fstat(int(dir.Fd()), &curSt); err != nil {
		return "", nil, 0, translate(err)
	}
	targetDev := curSt.Dev

	// Duplicate dir's fd so bestDir owns an independent handle to close safely.
	dupFD, err := unix.FcntlInt(dir.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		return "", nil, 0, translate(err)
	}
	bestDir := os.NewFile(uintptr(dupFD), "subvol")
	bestIno := curSt.Ino

	for targetDev != topSt.Dev || bestIno != topSt.Ino {
		candFD, openErr := unix.Openat(int(bestDir.Fd()), "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if openErr != nil {
			break
		}
		cand := os.NewFile(uintptr(candFD), "parent")
		var candSt unix.Stat_t
		if statErr := unix.Fstat(int(cand.Fd()), &candSt); statErr != nil || candSt.Dev != targetDev || candSt.Ino == bestIno {
			_ = cand.Close()
			break
		}
		// Ensure cand is still inside t.root before accepting it.
		if _, whereErr := t.where(cand); whereErr != nil {
			_ = cand.Close()
			break
		}
		_ = bestDir.Close()
		bestDir = cand
		bestIno = candSt.Ino
	}

	bestRel, err := t.where(bestDir)
	if err != nil {
		_ = bestDir.Close()
		return "", nil, 0, err
	}
	return bestRel, bestDir, targetDev, nil
}

// openTrashDir opens (and optionally creates when this person owns subvolDir)
// subvolDir/.acasa-trash/<uid>, strictly verifying O_NOFOLLOW, matching st_dev,
// no setuid/setgid/sticky/group-write/ACL on .acasa-trash, and private 0700 +
// no special bits + no ACL on <uid>.
func openTrashDir(subvolDir *os.File, subvolDev uint64, create bool) (*os.File, error) {
	euid := os.Geteuid()
	var subvolSt unix.Stat_t
	if err := unix.Fstat(int(subvolDir.Fd()), &subvolSt); err != nil {
		return nil, translate(err)
	}
	// C1: Self-create .acasa-trash ONLY when this person owns subvolDir and it
	// is not a setgid shared folder; in root-owned/shared subvolumes acasa-hostd
	// creates .acasa-trash (root:root 0755) and .acasa-trash/<uid> (0700).
	canCreateBase := create && int(subvolSt.Uid) == euid && subvolSt.Mode&unix.S_ISGID == 0

	base, err := openFolder(subvolDir, trashDirName)
	if errors.Is(err, unix.ENOENT) && canCreateBase {
		if mkErr := unix.Mkdirat(int(subvolDir.Fd()), trashDirName, 0o700); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
			return nil, translate(mkErr)
		}
		if err := flush(subvolDir); err != nil {
			return nil, translate(err)
		}
		base, err = openFolder(subvolDir, trashDirName)
	}
	if err != nil {
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil, ErrNotPossible
		}
		return nil, translate(err)
	}
	defer func() { _ = base.Close() }()

	var baseSt unix.Stat_t
	if err := unix.Fstat(int(base.Fd()), &baseSt); err != nil {
		return nil, translate(err)
	}
	if baseSt.Dev != subvolDev {
		return nil, ErrNotPossible
	}
	if baseSt.Uid != 0 && int(baseSt.Uid) != euid {
		return nil, ErrNotPossible
	}
	// Refuse setuid, setgid, sticky, group-writable, world-writable, or ACL on .acasa-trash.
	if baseSt.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX|0o022) != 0 {
		return nil, ErrNotPossible
	}
	if listed, err := hasList(base); err != nil || listed {
		return nil, ErrNotPossible
	}

	uidStr := strconv.Itoa(euid)
	uidDir, err := openFolder(base, uidStr)
	if errors.Is(err, unix.ENOENT) && create && int(baseSt.Uid) == euid {
		if mkErr := unix.Mkdirat(int(base.Fd()), uidStr, 0o700); mkErr != nil && !errors.Is(mkErr, unix.EEXIST) {
			return nil, translate(mkErr)
		}
		if err := flush(base); err != nil {
			return nil, translate(err)
		}
		uidDir, err = openFolder(base, uidStr)
	}
	if err != nil {
		if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
			return nil, ErrNotPossible
		}
		return nil, translate(err)
	}
	if err := private(uidDir); err != nil {
		_ = uidDir.Close()
		return nil, translate(err)
	}
	var uidSt unix.Stat_t
	if err := unix.Fstat(int(uidDir.Fd()), &uidSt); err != nil {
		_ = uidDir.Close()
		return nil, translate(err)
	}
	if uidSt.Dev != subvolDev || uidSt.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX) != 0 {
		_ = uidDir.Close()
		return nil, ErrNotPossible
	}
	if listed, err := hasList(uidDir); err != nil || listed {
		_ = uidDir.Close()
		return nil, ErrNotPossible
	}
	return uidDir, nil
}

func writeTrashMeta(uidDir *os.File, name string, meta trashMeta) error {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false) // it would make six letters out of each "&"
	if err := enc.Encode(meta); err != nil {
		return err
	}
	if int64(raw.Len()) > maxTrashMetaSize {
		return ErrNotPossible // nobody could read it again
	}
	fd, err := unix.Openat(int(uidDir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), name)
	_, writeErr := f.Write(raw.Bytes())
	syncErr := fsync(f)
	closeErr := f.Close()
	if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
		_ = unix.Unlinkat(int(uidDir.Fd()), name, 0)
		return err
	}
	return nil
}

func readTrashMeta(uidDir *os.File, id string) (trashMeta, error) {
	name := id + ".json"
	fd, err := unix.Openat(int(uidDir.Fd()), name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return trashMeta{}, translate(err)
	}
	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return trashMeta{}, translate(err)
	}
	if !info.Mode().IsRegular() || info.Size() > maxTrashMetaSize {
		return trashMeta{}, ErrNotPossible
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxTrashMetaSize+1))
	if err != nil || int64(len(raw)) > maxTrashMetaSize {
		return trashMeta{}, ErrNotPossible
	}
	var meta trashMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return trashMeta{}, ErrNotPossible
	}
	// I9: Validate every security-sensitive field of trash metadata.
	if meta.ID != id || meta.Name == "" || meta.TrashedMs <= 0 || meta.ExpiresMs < meta.TrashedMs {
		return trashMeta{}, ErrNotPossible
	}
	switch meta.Kind {
	case File, Folder, Other:
	default:
		return trashMeta{}, ErrNotPossible
	}
	if cleanedOrig, err := clean(meta.OriginalPath); err != nil || cleanedOrig == "." {
		return trashMeta{}, ErrNotPossible
	}
	return meta, nil
}

// sighting counts the days on which the worker has seen an item in the trash.
//
// A clock can be wrong by years: many small servers have no battery for it, and
// start with an old time until they reach the network. An item that came in
// under such a clock looks old, and under a clock that is ahead everything
// does. A wrong clock can add one day here, but never thirty.
type sighting struct {
	Days int   `json:"days"`
	Last int64 `json:"last"` // the last of these days, counted from 1970
}

const (
	// trashDays is one more than the retention, because the first and the last day aren't full ones.
	trashDays  = int(TrashRetention/(24*time.Hour)) + 1
	orphanDays = 2 // so that it can't belong to a move that is still going on

	sightingsName    = "seen.json"
	maxSightingsSize = 64 << 20
)

// again counts today, unless that has been done.
func (s sighting) again(now time.Time) sighting {
	today := now.Unix() / (24 * 60 * 60)
	switch {
	case s.Last == 0 || today < s.Last-1:
		// Seen for the first time. Or the clock went back, so the days until now may never have
		// been. One day back is only a correction around midnight.
		return sighting{0, today}
	case today > s.Last:
		return sighting{s.Days + 1, today}
	}
	return s
}

// readSightings returns nothing when the file is missing or damaged. Everything is then kept for longer.
func readSightings(uidDir *os.File) map[string]sighting {
	fd, err := unix.Openat(int(uidDir.Fd()), sightingsName, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	f := os.NewFile(uintptr(fd), sightingsName)
	defer func() { _ = f.Close() }()
	var seen map[string]sighting
	if json.NewDecoder(io.LimitReader(f, maxSightingsSize)).Decode(&seen) != nil {
		return nil
	}
	return seen
}

func writeSightings(uidDir *os.File, seen map[string]sighting) error {
	raw, err := json.Marshal(seen)
	if err != nil {
		return err
	}
	const next = sightingsName + ".new"
	fd, err := unix.Openat(int(uidDir.Fd()), next, unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), next)
	_, err = f.Write(raw)
	if err := errors.Join(err, fsync(f), f.Close()); err != nil {
		_ = unix.Unlinkat(int(uidDir.Fd()), next, 0)
		return err
	}
	return unix.Renameat(int(uidDir.Fd()), next, int(uidDir.Fd()), sightingsName)
}

type removeFrame struct {
	parent *os.File // borrowed for frame[0], owned by previous frame otherwise
	name   string
}

// removeAt iteratively removes name inside rootDir using fd-relative O_NOFOLLOW
// calls. It never follows symlinks, never crosses st_dev boundaries, uses
// O_PATH + /proc/self/fd for zero-TOCTOU chmod on 0000 user-owned directories
// (C5), and reopens directories between mutation batches so ext4 HTree/Btrfs
// never skips entries (C2). A folder with too many levels is taken apart: what
// is too deep moves up into rootDir, marked as gone, and follows afterwards.
func removeAt(ctx context.Context, rootDir *os.File, name string, expectedDev uint64) error {
	for names := []string{name}; len(names) > 0; names = names[1:] {
		tooDeep, err := removeTree(ctx, rootDir, names[0], expectedDev)
		if err != nil {
			return err
		}
		names = append(names, tooDeep...)
	}
	return nil
}

func removeTree(ctx context.Context, rootDir *os.File, name string, expectedDev uint64) (tooDeep []string, err error) {
	if err := ctx.Err(); err != nil {
		return tooDeep, err
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(rootDir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return tooDeep, nil
		}
		return tooDeep, err
	}
	if st.Mode&unix.S_IFMT != unix.S_IFDIR {
		if err := unix.Unlinkat(int(rootDir.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
			return tooDeep, err
		}
		return tooDeep, nil
	}
	if st.Dev != expectedDev {
		return tooDeep, ErrNotPossible
	}

	stack := []removeFrame{{parent: rootDir, name: name}}
	openDirs := []*os.File{}
	defer func() {
		for i := len(openDirs) - 1; i >= 0; i-- {
			_ = openDirs[i].Close()
		}
	}()

	for len(stack) > 0 {
		if err := ctx.Err(); err != nil {
			return tooDeep, err
		}
		top := stack[len(stack)-1]
		child, err := openOwnedDirForDelete(top.parent, top.name, expectedDev)
		if errors.Is(err, unix.ENOENT) {
			stack = stack[:len(stack)-1]
			if len(openDirs) > 0 && len(openDirs) == len(stack) {
				_ = openDirs[len(openDirs)-1].Close()
				openDirs = openDirs[:len(openDirs)-1]
			}
			continue
		}
		if err != nil {
			return tooDeep, err
		}

		// Read one small batch; unlink all non-directories in it, and capture
		// the first subdirectory (if any) without retaining DirEntry slices.
		entries, readErr := child.ReadDir(128)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			_ = child.Close()
			return tooDeep, readErr
		}
		if len(entries) == 0 {
			_ = child.Close()
			if err := unix.Unlinkat(int(top.parent.Fd()), top.name, unix.AT_REMOVEDIR); err != nil && !errors.Is(err, unix.ENOENT) {
				return tooDeep, err
			}
			stack = stack[:len(stack)-1]
			if len(openDirs) > 0 && len(openDirs) == len(stack) {
				_ = openDirs[len(openDirs)-1].Close()
				openDirs = openDirs[:len(openDirs)-1]
			}
			continue
		}

		var nextSubdir string
		unlinked := 0
		for _, d := range entries {
			if err := ctx.Err(); err != nil {
				_ = child.Close()
				return tooDeep, err
			}
			ename := d.Name()
			var est unix.Stat_t
			if err := unix.Fstatat(int(child.Fd()), ename, &est, unix.AT_SYMLINK_NOFOLLOW); err != nil {
				if errors.Is(err, unix.ENOENT) {
					continue
				}
				_ = child.Close()
				return tooDeep, err
			}
			if est.Mode&unix.S_IFMT == unix.S_IFDIR {
				if est.Dev != expectedDev {
					_ = child.Close()
					return tooDeep, ErrNotPossible
				}
				if nextSubdir == "" {
					nextSubdir = ename
				}
				continue
			}
			if err := unix.Unlinkat(int(child.Fd()), ename, 0); err != nil && !errors.Is(err, unix.ENOENT) {
				_ = child.Close()
				return tooDeep, err
			}
			unlinked++
		}

		if nextSubdir != "" {
			if len(stack) >= maxDeleteDepth {
				moved, err := moveUp(rootDir, child, nextSubdir, expectedDev)
				_ = child.Close()
				if err != nil {
					return tooDeep, err
				}
				tooDeep = append(tooDeep, moved)
				continue
			}
			openDirs = append(openDirs, child)
			stack = append(stack, removeFrame{parent: child, name: nextSubdir})
			continue
		}

		// Close child after unlinking batch so next iteration reopens from offset 0 (C2).
		_ = child.Close()
		if unlinked == 0 {
			return tooDeep, ErrNotPossible
		}
	}
	return tooDeep, nil
}

// moveUp puts a folder that is too deep next to the item that it is in.
func moveUp(rootDir, parent *os.File, name string, expectedDev uint64) (string, error) {
	dir, err := openOwnedDirForDelete(parent, name, expectedDev) // which also makes sure that it can be moved
	if err != nil {
		return "", err
	}
	_ = dir.Close()
	moved := rand.Text() + goneSuffix
	return moved, unix.Renameat2(int(parent.Fd()), name, int(rootDir.Fd()), moved, unix.RENAME_NOREPLACE)
}

// openOwnedDirForDelete opens a directory with O_NOFOLLOW|O_DIRECTORY, verifies
// st_dev, and if 0000/0500 owned by euid restores 0700 via O_PATH + /proc/self/fd
// (zero TOCTOU, C5).
func openOwnedDirForDelete(parent *os.File, name string, expectedDev uint64) (*os.File, error) {
	child, err := openFolder(parent, name)
	if errors.Is(err, unix.EACCES) {
		pathFD, pErr := unix.Openat(int(parent.Fd()), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if pErr == nil {
			var pst unix.Stat_t
			if fErr := unix.Fstat(pathFD, &pst); fErr == nil &&
				pst.Mode&unix.S_IFMT == unix.S_IFDIR &&
				pst.Dev == expectedDev &&
				int(pst.Uid) == os.Geteuid() {
				_ = unix.Fchmodat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", pathFD), (pst.Mode&0o7777)|0o700, 0)
			}
			_ = unix.Close(pathFD)
			child, err = openFolder(parent, name)
		}
	}
	if err != nil {
		return nil, err
	}
	var childSt unix.Stat_t
	if err := unix.Fstat(int(child.Fd()), &childSt); err != nil {
		_ = child.Close()
		return nil, err
	}
	if childSt.Dev != expectedDev {
		_ = child.Close()
		return nil, ErrNotPossible
	}
	if int(childSt.Uid) == os.Geteuid() && childSt.Mode&0o700 != 0o700 {
		_ = unix.Fchmod(int(child.Fd()), (childSt.Mode&0o7777)|0o700)
	}
	return child, nil
}

func cleanSubvol(p string) (string, error) {
	if strings.ContainsRune(p, utf8.RuneError) {
		return "", ErrBadName
	}
	return clean(p)
}

func validTrashID(id string) bool {
	if len(id) < 8 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isUpper := c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if !isUpper && !isDigit {
			return false
		}
	}
	return true
}

func displaySubvol(rel string) string {
	if rel == "." {
		return ""
	}
	return rel
}

func kindFromMode(mode uint32) Kind {
	switch mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return Folder
	case unix.S_IFREG:
		return File
	default:
		return Other
	}
}
