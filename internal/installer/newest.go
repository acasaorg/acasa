package installer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/acasaorg/acasa/internal/channel"
	"github.com/acasaorg/acasa/internal/release"
)

// patience is how long a download in the terminal waits for the internet.
const patience = time.Minute

// longestDownload is as long as acasa-hostd gives the web interface. The lock is
// held meanwhile, so a website that sends very slowly must not keep it.
var longestDownload = time.Hour

// UpdateNewest finds the newest version, downloads it, and installs it. It is for
// whoever can't reach the web interface.
func UpdateNewest(ctx context.Context, out io.Writer) error {
	from, unlock, err := begin(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	say := sayTo(out)
	source := channel.Built()
	r, err := newest(ctx, source, from)
	if err != nil {
		return err
	}
	if r == nil {
		say("There is no newer version than acasa %s", from)
		return nil
	}
	archive, err := download(ctx, source, r, say)
	if err != nil {
		return err
	}
	_, err = replace(ctx, from, archive, r.Version, say)
	return err
}

// newest checks the list like acasa-hostd does, and remembers the same numbers.
func newest(ctx context.Context, source channel.Source, installed string) (*channel.Release, error) {
	name := channel.Of(installed)
	if !source.Known() || name == "" {
		return nil, fmt.Errorf("acasa %s doesn't look for new versions yet. With one that you have downloaded, use: sudo acasa update <archive>", installed)
	}
	file, err := source.File(ctx, name)
	if err != nil {
		return nil, err
	}
	// Only now, because acasa-hostd may have saved newer numbers meanwhile.
	path := filepath.Join(at.Hostd, channel.SeenFile)
	seen, err := channel.LoadSeen(path)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	l, err := channel.Open(file, source.Key, name, seen, now)
	if errors.Is(err, channel.ErrEnded) || errors.Is(err, channel.ErrClock) {
		err = fmt.Errorf("%w. This server thinks that it is %s", err, now.Format(time.DateTime))
	}
	if err != nil {
		return nil, err
	}
	if l.Seen() != seen {
		if err := l.Seen().Save(path); err != nil {
			return nil, err
		}
	}
	return l.Next(installed, channel.Processor, channel.AtOnce), nil
}

// download goes on with what an earlier command has left.
func download(ctx context.Context, source channel.Source, r *channel.Release, say say) (path string, err error) {
	archive := r.Archives[channel.Processor]
	path = filepath.Join(at.Updater, "download-"+archive.SHA256)
	old, err := filepath.Glob(filepath.Join(at.Updater, "download-*"))
	if err != nil {
		return "", err
	}
	for _, other := range old {
		if other != path {
			if err := release.Remove(other); err != nil {
				return "", err
			}
		}
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW, 0o600) //nolint:gosec // our own path
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	done, told := info.Size(), int64(-1)
	free, needed, err := at.Space()
	if err != nil {
		return "", err
	}
	if needed += max(0, archive.Size-done); free < needed { // a part may be here already
		return "", fmt.Errorf("only %d MB are free, and this update needs %d MB", free>>20, needed>>20)
	}
	tell := func() {
		if tenth := done * 10 / archive.Size; tenth > told {
			told = tenth
			say("Downloading acasa %s: %d of %d MB", r.Version, done/1e6, archive.Size/1e6)
		}
	}
	tell()
	limited, stop := context.WithTimeoutCause(ctx, longestDownload, errors.New("it took too long"))
	defer stop()
	err = source.Archive(limited, r.Version, done, archive.Size, patience, func(data []byte) error {
		n, err := f.Write(data)
		done += int64(n)
		tell()
		return err
	})
	if err != nil {
		if ctx.Err() == nil && limited.Err() != nil {
			err = context.Cause(limited)
		}
		return "", fmt.Errorf("the download stopped. The same command goes on where it was: %w", err)
	}
	if err := f.Sync(); err != nil {
		return "", err
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, io.NewSectionReader(f, 0, done)); err != nil {
		return "", err
	}
	if hex.EncodeToString(sum.Sum(nil)) != archive.SHA256 {
		return "", errors.Join(errors.New("the download isn't what acasa has signed, so it is deleted. Nothing has changed"), release.Remove(path))
	}
	return path, nil
}
