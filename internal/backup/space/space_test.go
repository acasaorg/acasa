package space

import (
	"errors"
	"io/fs"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFull(t *testing.T) {
	for _, no := range []error{unix.ENOSPC, unix.EDQUOT} {
		if err := Full(&fs.PathError{Op: "mkdir", Path: "/x", Err: no}); !errors.Is(err, ErrFull) || !errors.Is(err, no) {
			t.Errorf("%v became %v", no, err)
		}
	}
	for _, other := range []error{nil, unix.EACCES} {
		if err := Full(other); !errors.Is(err, other) || errors.Is(err, ErrFull) {
			t.Errorf("%v became %v", other, err)
		}
	}
}
