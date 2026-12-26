package release

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// MaxSize is far more than a release needs, and little enough for every disk
// that has the free space of an installation.
const MaxSize = 500 << 20

// Unpack checks an archive, and puts its release next to the place that its
// version gets. Place finishes the work. Nothing in the archive decides where a file goes.
func Unpack(archive string, p Paths) (version, target string, err error) {
	f, err := os.Open(archive) //nolint:gosec // root on this server chose it
	if err != nil {
		return "", "", err
	}
	defer func() { _ = f.Close() }()
	packed, err := gzip.NewReader(f)
	if err != nil {
		return "", "", fmt.Errorf("%s is not an archive of acasa: %w", archive, err)
	}
	// The version is only known afterwards, so the first place has another name.
	unnamed := p.Releases + "/new"
	if err := fill(unnamed, func(add func(string, io.Reader) error) error {
		if err := eachFile(tar.NewReader(io.LimitReader(packed, MaxSize)), add); err != nil {
			return err
		}
		return wholeStream(packed)
	}); err != nil {
		return "", "", fmt.Errorf("unpack %s: %w", archive, err)
	}
	version, err = Version(Staged(unnamed))
	if err != nil {
		return "", "", errors.Join(fmt.Errorf("%s is not a whole release: %w", archive, err), RemoveAll(Staged(unnamed)))
	}
	target = p.Release(version)
	if err := RemoveAll(Staged(target)); err != nil {
		return "", "", err
	}
	return version, target, Replace(Staged(unnamed), Staged(target))
}

// wholeStream reads what is after the last file. Only then gzip compares its
// checksum, and a damaged download shows.
func wholeStream(packed io.Reader) error {
	const most = 1 << 20 // tar only fills up its last block
	n, err := io.Copy(io.Discard, io.LimitReader(packed, most))
	if err == nil && n == most {
		err = errors.New("there is something after the last file")
	}
	return err
}

// maxFiles is far more than a release needs. Empty files take space, too.
const maxFiles = 10_000

func eachFile(in *tar.Reader, add func(string, io.Reader) error) error {
	seen, left := map[string]bool{}, int64(MaxSize)
	for {
		h, err := in.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name, ok := strings.CutPrefix(h.Name, "acasa/")
		if h.Typeflag == tar.TypeDir {
			continue
		}
		if !ok || h.Typeflag != tar.TypeReg || !mayHave(name) || seen[name] {
			return fmt.Errorf("%q doesn't belong to a release", h.Name)
		}
		if seen[name] = true; len(seen) > maxFiles {
			return fmt.Errorf("a release has at most %d files", maxFiles)
		}
		// Not the size in the archive: a sparse file is small there, and large on the disk.
		if left -= h.Size; h.Size < 0 || left < 0 {
			return fmt.Errorf("a release has at most %d MB", MaxSize>>20)
		}
		if err := add(name, in); err != nil {
			return err
		}
	}
}
