// Package space writes files without filling the disk, on which acasa and other
// programs still have to work.
package space

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"time"

	"golang.org/x/sys/unix"
)

// Reserve stays free on every disk.
const Reserve = 128 << 20

// ErrFull means that the disk has too little space. Nothing of acasa's own data
// has changed.
var ErrFull = errors.New("the disk has too little space")

// Need fails when the disk of a folder can't take so many bytes.
func Need(folder string, size int64) error {
	var disk unix.Statfs_t
	if err := unix.Statfs(folder, &disk); err != nil {
		return &os.PathError{Op: "look at the disk of", Path: folder, Err: err}
	}
	if free := bytes(disk); size < 0 || size > free-Reserve {
		return fmt.Errorf("%w: %s has %d MB free, and this needs %d MB", ErrFull, folder, free>>20, (max(size, 0)+Reserve)>>20)
	}
	return nil
}

// Full makes ErrFull of what Linux says when nothing at all is left.
func Full(err error) error {
	if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT) {
		return fmt.Errorf("%w: %w", ErrFull, err)
	}
	return err
}

func bytes(disk unix.Statfs_t) int64 {
	free := float64(disk.Bavail) * float64(disk.Bsize)
	return int64(min(free, math.MaxInt64/2))
}

// Writer writes to a file, and stops before the disk is full.
type Writer struct {
	File    *os.File
	checked int64 // so many bytes may still come before the next look
}

func (w *Writer) Write(p []byte) (int, error) {
	if w.checked -= int64(len(p)); w.checked < 0 {
		const step = 16 << 20
		if err := Need(w.File.Name(), int64(len(p))+step); err != nil {
			return 0, err
		}
		w.checked = step
	}
	return w.File.Write(p)
}

// Watch ends ctx when a disk gets too full while another program writes to it. stop
// returns ErrFull then.
func Watch(ctx context.Context, folder string) (_ context.Context, stop func() error) {
	ctx, cancel := context.WithCancelCause(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
				if err := Need(folder, 0); errors.Is(err, ErrFull) {
					cancel(err)
				}
			}
		}
	}()
	return ctx, func() error {
		cancel(nil)
		<-ended
		if err := context.Cause(ctx); errors.Is(err, ErrFull) {
			return err
		}
		return nil
	}
}
