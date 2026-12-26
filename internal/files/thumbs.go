package files

import (
	"context"
	"errors"
	"io/fs"

	"github.com/acasaorg/acasa/internal/thumbs"
)

// EnableThumbnails attaches an on-demand and background thumbnail generator
// rooted at t's folder and caching into cacheDir (which must be an 0700
// directory owned by the current EUID outside the files folder).
func (t *Tree) EnableThumbnails(cacheDir string) error {
	return t.EnableThumbnailsWithConfig(thumbs.Config{
		SourceDir: t.rootDir,
		CacheDir:  cacheDir,
	})
}

// EnableThumbnailsWithConfig attaches a thumbnail generator with custom options
// (for example, an OS-installed FFmpeg video renderer). SourceDir is always
// forced to t's root folder so thumbnails can never escape it.
func (t *Tree) EnableThumbnailsWithConfig(cfg thumbs.Config) error {
	cfg.SourceDir = t.rootDir
	gen, err := thumbs.NewGenerator(cfg)
	if err != nil {
		return translateThumbErr(err)
	}
	t.thumbMu.Lock()
	if t.closed {
		t.thumbMu.Unlock()
		_ = gen.Close()
		return fs.ErrClosed
	}
	if t.thumbGen != nil {
		t.thumbMu.Unlock()
		_ = gen.Close()
		return errors.New("files: thumbnails already enabled")
	}
	t.thumbGen = gen
	t.thumbMu.Unlock()
	return nil
}

func (t *Tree) thumbnails() *thumbs.Generator {
	t.thumbMu.RLock()
	gen := t.thumbGen
	t.thumbMu.RUnlock()
	return gen
}

// Thumbnail renders or returns a cached thumbnail for filePath at the quantized
// longest-edge width (0 uses thumbs.DefaultWidth). Hidden .acasa-* paths and
// symlinks are always refused.
func (t *Tree) Thumbnail(ctx context.Context, filePath string, width int) (thumbs.Result, error) {
	rel, err := clean(filePath)
	if err != nil || rel == "." {
		return thumbs.Result{}, ErrBadName
	}
	gen := t.thumbnails()
	if gen == nil {
		return thumbs.Result{}, ErrNotPossible
	}
	res, err := gen.Get(ctx, rel, width)
	if err != nil {
		return thumbs.Result{}, translateThumbErr(err)
	}
	return res, nil
}

// EnqueueThumbnail schedules background thumbnail generation for filePath
// without blocking the caller. It returns false when thumbnails are disabled,
// the path is invalid or hidden (.acasa-*), or the queue is full/deduplicated.
func (t *Tree) EnqueueThumbnail(filePath string, width int) bool {
	rel, err := clean(filePath)
	if err != nil || rel == "." {
		return false
	}
	gen := t.thumbnails()
	if gen == nil {
		return false
	}
	return gen.EnqueueBackground(rel, width)
}

func translateThumbErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	switch {
	case errors.Is(err, thumbs.ErrIconFallback):
		return ErrNoThumbnail
	case errors.Is(err, thumbs.ErrInvalidPath):
		return ErrBadName
	case errors.Is(err, thumbs.ErrNotRegularFile):
		return ErrNotAFile
	case errors.Is(err, thumbs.ErrInsecureDir):
		return ErrNotPossible
	}
	return translate(err)
}
