package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/platform"
)

var (
	// ErrNoBackups means that there is nothing in the folder. The disk is
	// probably not connected.
	ErrNoBackups = errors.New("there are no backups in this folder. Is the disk connected?")
	// ErrFolder means that acasa doesn't use this folder for backups.
	ErrFolder = errors.New("this folder can't be used for backups")
)

func unusable(why string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrFolder, fmt.Sprintf(why, args...))
}

// checkFolder refuses a folder that somebody without root rights could exchange
// while acasa works with it.
func checkFolder(folder, home string) error {
	if !filepath.IsAbs(folder) || filepath.Clean(folder) != folder || folder == "/" {
		return unusable("write its whole path, such as /mnt/backup/acasa")
	}
	if !platform.Bindable(folder) {
		return unusable("its path has a character that systemd reads in another way")
	}
	if target, err := filepath.EvalSymlinks(home); err != nil {
		return err
	} else if inside(folder, home) || inside(folder, target) {
		return unusable("it is inside acasa's own folder")
	}
	for path := folder; ; path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w (%s is missing)", ErrNoBackups, path)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return unusable("%s is a link or a file", path)
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		if owner != 0 && int(owner) != os.Geteuid() {
			return unusable("%s belongs to somebody else", path)
		}
		// In a folder such as /tmp, nobody can exchange what belongs to root.
		if info.Mode().Perm()&0o022 != 0 && (path == folder || info.Mode()&fs.ModeSticky == 0) {
			return unusable("others can write to %s", path)
		}
		if path == "/" {
			return nil
		}
	}
}

func inside(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

func isEmpty(folder string) (bool, error) {
	f, err := os.Open(folder) //nolint:gosec // checked before
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(-1)
	for _, name := range names {
		if name != "lost+found" { // of a new disk
			return false, err
		}
	}
	return err == nil, err
}

// checkContent looks at every name in the folder, and opens nothing. A pipe
// would make restic wait for ever, and a link could lead anywhere.
func checkContent(ctx context.Context, folder string) error {
	if _, err := os.Lstat(filepath.Join(folder, "config")); errors.Is(err, fs.ErrNotExist) {
		if empty, err := isEmpty(folder); err != nil || empty {
			return errors.Join(err, ErrNoBackups)
		}
		return fmt.Errorf("%w: the file config is missing", ErrDamaged)
	}
	return walk(ctx, folder, func(path string, d fs.DirEntry) error {
		if !d.IsDir() && !d.Type().IsRegular() {
			return fmt.Errorf("%w: %q is neither a file nor a folder", ErrDamaged, path)
		}
		return nil
	})
}

// walk goes through a folder without following links.
func walk(ctx context.Context, folder string, visit func(string, fs.DirEntry) error) error {
	return filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err := errors.Join(err, ctx.Err()); err != nil {
			return err
		}
		if d.IsDir() && path == filepath.Join(folder, "lost+found") {
			return fs.SkipDir
		}
		return visit(path, d)
	})
}

// forget flushes the whole disk, and asks Linux to drop the files of the folder
// from memory. The test then reads what the disk really has.
func forget(ctx context.Context, folder string) error {
	return walk(ctx, folder, func(path string, d fs.DirEntry) error {
		if !d.Type().IsRegular() && path != folder {
			return nil
		}
		f, err := openOnly(path)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		if path == folder {
			return unix.Syncfs(int(f.Fd())) //nolint:gosec // a file number always fits
		}
		return unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_DONTNEED) //nolint:gosec // a file number always fits
	})
}

func openOnly(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0) //nolint:gosec // inside a checked folder
}

var halfWritten = regexp.MustCompile(`^[0-9a-f]{64}-tmp-[0-9]+$`)

// removeHalfWritten deletes what restic left when the power went off. It is a day
// old, so no other server is still writing it. These files never belong to a backup.
func removeHalfWritten(ctx context.Context, folder string) error {
	return walk(ctx, folder, func(path string, d fs.DirEntry) error {
		if !d.Type().IsRegular() || !halfWritten.MatchString(d.Name()) {
			return nil
		}
		info, err := d.Info()
		if err != nil || time.Since(info.ModTime()) < 24*time.Hour {
			return err
		}
		return os.Remove(path)
	})
}

// keysAreWhole says whether the files that restic opens with the key are as they
// were made. Each has its own SHA-256 as its name.
func keysAreWhole(folder string) bool {
	folder = filepath.Join(folder, "keys")
	entries, err := os.ReadDir(folder)
	if err != nil || len(entries) == 0 {
		return false
	}
	for _, e := range entries {
		f, err := openOnly(filepath.Join(folder, e.Name()))
		if err != nil {
			return false
		}
		sum := sha256.New()
		_, err = io.Copy(sum, io.LimitReader(f, 1<<20))
		if errors.Join(err, f.Close()) != nil || hex.EncodeToString(sum.Sum(nil)) != e.Name() {
			return false
		}
	}
	return true
}
