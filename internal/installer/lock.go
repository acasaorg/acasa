package installer

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

const lockFile = "/run/acasa-command.lock" // held while a command changes the installation

// alone keeps two commands from changing the same files at once.
func alone() (unlock func(), err error) {
	unlock, free, err := lock(lockFile)
	if err == nil && !free {
		err = errors.New("another command is installing or removing acasa right now")
	}
	return unlock, err
}

// lock makes sure that only one program does something. Linux lets go of the
// lock when that program ends, however it ends.
func lock(path string) (unlock func(), free bool, err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600) //nolint:gosec // our own path
	if err != nil {
		return nil, false, err
	}
	err = unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB) //nolint:gosec // a file number always fits
	if errors.Is(err, unix.EWOULDBLOCK) {
		return nil, false, f.Close()
	}
	if err != nil {
		return nil, false, errors.Join(err, f.Close())
	}
	return func() { _ = f.Close() }, true, nil
}
