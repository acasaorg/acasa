package files

import (
	"errors"
	"os"
	"strconv"

	"golang.org/x/sys/unix"
)

// subvolumeRoot walks up from dir via fd-relative openat("..") (zero path
// TOCTOU, I1) while st_dev matches dir's st_dev and stops at t.root's (dev, ino).
// It also stops where the same disk is mounted a second time, because nothing
// can be moved from there either.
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
	targetMount := mountOf(dir)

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
		if statErr := unix.Fstat(int(cand.Fd()), &candSt); statErr != nil || candSt.Dev != targetDev || candSt.Ino == bestIno || mountOf(cand) != targetMount {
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

// mountOf says which mount a folder belongs to, or 0 when the kernel is too old to tell.
func mountOf(dir *os.File) uint64 {
	var st unix.Statx_t
	if err := unix.Statx(int(dir.Fd()), "", unix.AT_EMPTY_PATH, unix.STATX_MNT_ID, &st); err != nil {
		return 0
	}
	return st.Mnt_id
}

// ownFolder opens this person's folder inside one of acasa's own, such as
// .acasa-trash/1002, without following links. Whoever may write around it can
// put another folder there, so it must belong to root or this person, nobody
// else may change it, and only this person may enter the inner one.
//
// With create, it makes them when the folder around belongs to this person.
// Everywhere else acasa-hostd makes them, and ErrNotSetUp says that it hasn't.
func ownFolder(subvolDir *os.File, subvolDev uint64, name string, create bool) (*os.File, error) {
	var around unix.Stat_t
	if err := unix.Fstat(int(subvolDir.Fd()), &around); err != nil {
		return nil, translate(err)
	}
	mine := int(around.Uid) == os.Geteuid() && around.Mode&unix.S_ISGID == 0
	base, err := openOwn(subvolDir, name, create, mine)
	if err != nil {
		return nil, err
	}
	defer func() { _ = base.Close() }()
	owner, err := checkOwn(base, subvolDev, 0o022)
	if err != nil {
		return nil, err
	}

	inner, err := openOwn(base, strconv.Itoa(os.Geteuid()), create, owner == os.Geteuid())
	if err != nil {
		return nil, err
	}
	if owner, err = checkOwn(inner, subvolDev, 0o077); err == nil && owner != os.Geteuid() {
		err = ErrNotPossible
	}
	if err != nil {
		_ = inner.Close()
		return nil, err
	}
	return inner, nil
}

func openOwn(in *os.File, name string, create, mine bool) (*os.File, error) {
	dir, err := openFolder(in, name)
	if errors.Is(err, unix.ENOENT) && create {
		if !mine {
			return nil, ErrNotSetUp
		}
		if err := unix.Mkdirat(int(in.Fd()), name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
			return nil, translate(err)
		}
		if err := flush(in); err != nil {
			return nil, translate(err)
		}
		dir, err = openFolder(in, name)
	}
	if errors.Is(err, unix.ENOTDIR) || errors.Is(err, unix.ELOOP) {
		return nil, ErrNotPossible
	}
	return dir, translate(err)
}

// checkOwn refuses a folder on another disk, with an owner other than root and
// this person, with an access list or special bits, or with any of these rights.
func checkOwn(dir *os.File, subvolDev uint64, forbidden uint32) (owner int, err error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(dir.Fd()), &st); err != nil {
		return 0, translate(err)
	}
	owner = int(st.Uid)
	if st.Dev != subvolDev || owner != 0 && owner != os.Geteuid() ||
		st.Mode&(unix.S_ISUID|unix.S_ISGID|unix.S_ISVTX|forbidden) != 0 {
		return 0, ErrNotPossible
	}
	if listed, err := hasList(dir); err != nil || listed {
		return 0, ErrNotPossible
	}
	return owner, nil
}
