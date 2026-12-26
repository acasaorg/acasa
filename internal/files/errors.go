package files

import (
	"errors"
	"io/fs"
	"syscall"
)

// Error is a refusal that the apps turn into a sentence.
type Error struct{ Code string }

// Error implements error.
func (e *Error) Error() string { return e.Code }

// What can be refused. After each of them, nothing has changed on the disk.
var (
	ErrNotFound       = &Error{"not_found"}
	ErrParentNotFound = &Error{"parent_not_found"}
	ErrNotAllowed     = &Error{"not_allowed"} // by the kernel, for this person
	ErrNameTaken      = &Error{"name_taken"}
	ErrBadName        = &Error{"bad_name"}
	ErrOutside        = &Error{"outside"} // a link leads out of the folders
	ErrNotAFolder     = &Error{"not_a_folder"}
	ErrNotAFile       = &Error{"not_a_file"}
	ErrIntoItself     = &Error{"into_itself"}
	ErrOtherDisk      = &Error{"other_disk"} // or another subvolume: a move would be a copy
	ErrBusy           = &Error{"busy"}       // another program holds the file for a moment
	ErrDiskFull       = &Error{"disk_full"}
	ErrReadOnly       = &Error{"read_only"}
	ErrNotPossible    = &Error{"not_possible"}   // this file system, or this folder, can't do it safely
	ErrPartlyDeleted  = &Error{"partly_deleted"} // its deletion has started, so parts of it may be missing
	ErrNotSetUp       = &Error{"not_set_up"}     // acasa-hostd hasn't made the folder for the trash or for uploads here
	ErrNoThumbnail    = &Error{"no_thumbnail"}   // file exists, but no thumbnail can be rendered (show icon)
)

// translate finds the refusal behind an error of the kernel or of os.Root.
// Everything else stays as it is: a bug, or a disk that fails.
func translate(err error) error {
	var known *Error
	var errno syscall.Errno
	switch {
	case err == nil, errors.As(err, &known), errors.Is(err, fs.ErrClosed), errors.Is(err, fs.ErrInvalid) && !errors.As(err, &errno):
		return err
	case !errors.As(err, &errno):
		// os.Root has no name for this error. It is the only one that doesn't come from the kernel.
		var path *fs.PathError
		if errors.As(err, &path) {
			return ErrOutside
		}
		return err
	}
	switch errno {
	case syscall.ENOENT:
		return ErrNotFound
	case syscall.EACCES, syscall.EPERM:
		return ErrNotAllowed
	case syscall.EEXIST, syscall.ENOTEMPTY:
		return ErrNameTaken
	case syscall.ENAMETOOLONG:
		return ErrBadName
	case syscall.ELOOP:
		return ErrOutside
	case syscall.ENOTDIR:
		return ErrNotAFolder
	case syscall.EISDIR, syscall.ENXIO:
		return ErrNotAFile
	case syscall.EAGAIN: // a lease, for example of Samba
		return ErrBusy
	case syscall.EXDEV:
		return ErrOtherDisk
	case syscall.ENOSPC, syscall.EDQUOT:
		return ErrDiskFull
	case syscall.EROFS:
		return ErrReadOnly
	case syscall.EINVAL, syscall.ENOSYS, syscall.EOPNOTSUPP, syscall.EBUSY: // EBUSY: a disk is mounted there
		return ErrNotPossible
	}
	return err
}
