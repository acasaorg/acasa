package files

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// uploadRetention is how long an unfinished upload waits for its next byte. A
// phone can be without a network for some days.
const uploadRetention = 7 * 24 * time.Hour

// Tidy removes what nobody will finish any more: uploads that nobody has
// touched for a week, and copies that were cut off. The worker calls it at its start.
func (t *Tree) Tidy(ctx context.Context) error {
	index, closeIndex, err := t.openUploadIndexDir("", nil, false)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	defer closeIndex()
	return t.tidyUploads(ctx, index, index)
}

// tidyUploads deletes the old ones of all uploads whose description or part is
// in dir. The dates come from the clock, so one that is far ahead can end uploads too early. Then the
// client sends the file again: it still has it.
func (t *Tree) tidyUploads(ctx context.Context, index, dir *os.File) error {
	names, err := namesIn(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		if id, ok := strings.CutSuffix(name, descriptionEnd); ok && validUploadID(id) {
			errs = append(errs, t.tidyCopy(ctx, index, id))
			continue
		}
		if id, ok := strings.CutSuffix(name, copyEnd); ok && validUploadID(id) {
			errs = append(errs, tidyLostCopy(ctx, index, dir, name, id))
			continue
		}
		id, ok := strings.CutSuffix(name, ".json")
		if !ok {
			id, ok = strings.CutSuffix(name, ".part")
		}
		if ok && validUploadID(id) {
			errs = append(errs, t.tidyUpload(index, dir, id))
		}
	}
	return errors.Join(errs...)
}

func (t *Tree) tidyUpload(index, dir *os.File, id string) error {
	release := t.uploads().acquireIdle(id)
	if release == nil {
		return nil // somebody writes it right now
	}
	defer release()

	if old, err := unusedFor(index, id+".json", uploadRetention); err != nil || !old {
		return err
	}
	stage := dir
	if _, own, _, closeDirs, err := t.openUploadDirs(id, ".json"); err == nil {
		defer closeDirs()
		stage = own // the description says where the part is
	}
	if old, err := unusedFor(stage, id+".part", uploadRetention); err != nil || !old {
		return err
	}
	return errors.Join(removeFile(stage, id+".part"), removeFile(index, id+".json"))
}

func removeFile(dir *os.File, name string) error {
	if err := unix.Unlinkat(int(dir.Fd()), name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return translate(err)
	}
	return nil
}

// tidyLostCopy removes a copy whose description is gone, for example because
// somebody renamed the shared folder that it is in. Its own date is that of the
// source, so the kernel's time counts.
func tidyLostCopy(ctx context.Context, index, dir *os.File, name, id string) error {
	if described, err := exists(index, id+descriptionEnd); err != nil || described {
		return translate(err)
	}
	var st unix.Stat_t
	if err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return translate(err)
	}
	if time.Since(time.Unix(st.Ctim.Unix())) < lostAfter {
		return nil
	}
	return translate(removeAt(ctx, dir, name, st.Dev))
}

// lostAfter is far longer than any copy takes. Shorter in a test.
var lostAfter = uploadRetention

// unusedFor says whether a file was last changed so long ago, or isn't there at all.
func unusedFor(dir *os.File, name string, age time.Duration) (bool, error) {
	var st unix.Stat_t
	err := unix.Fstatat(int(dir.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return true, nil
	}
	return time.Since(time.Unix(st.Mtim.Unix())) >= age, translate(err)
}

// namesIn returns every name in a folder that was opened before, and that stays open.
func namesIn(dir *os.File) ([]string, error) {
	if _, err := dir.Seek(0, io.SeekStart); err != nil {
		return nil, translate(err)
	}
	names, err := dir.Readdirnames(-1)
	return names, translate(err)
}
