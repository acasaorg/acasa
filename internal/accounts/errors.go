package accounts

import (
	"errors"
	"time"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Error is a problem that a person can do something about. The apps turn the
// code into a sentence in the person's language.
type Error struct {
	Code string
	// Wait is how long the person has to wait, or 0.
	Wait time.Duration
}

func (e *Error) Error() string { return e.Code }

// Is compares the codes, so that an error with a Wait matches too.
func (e *Error) Is(target error) bool {
	var t *Error
	return errors.As(target, &t) && t.Code == e.Code
}

// Problems with accounts.
var (
	ErrBadName          = &Error{Code: "bad_name"}
	ErrNameTaken        = &Error{Code: "name_taken"}
	ErrNotFound         = &Error{Code: "not_found"}
	ErrIsAdmin          = &Error{Code: "is_admin"}
	ErrPasswordTooShort = &Error{Code: "password_too_short"}
	ErrPasswordTooLong  = &Error{Code: "password_too_long"}
	ErrPasswordCommon   = &Error{Code: "password_common"}
	ErrSamePassword     = &Error{Code: "password_same"}
	ErrWrongPassword    = &Error{Code: "wrong_name_or_password"}
	ErrWait             = &Error{Code: "too_many_attempts"}
	ErrFirstPassword    = &Error{Code: "must_change_password"}
	ErrPasswordExpired  = &Error{Code: "first_password_expired"}
	ErrBusy             = &Error{Code: "busy"}
	ErrSignedOut        = &Error{Code: "signed_out"}
	ErrTwoPeople        = &Error{Code: "two_people"} // people see signed_out
	ErrTooManyCookies   = &Error{Code: "too_many_cookies"}
	ErrWrongCode        = &Error{Code: "wrong_setup_code"}
	ErrClaimed          = &Error{Code: "already_claimed"}
	ErrDamaged          = &Error{Code: "credentials_damaged"}
	ErrHostDown         = &Error{Code: "host_unavailable"}
	ErrUpdating         = &Error{Code: "updating"}
)

// fromHost translates the reasons of acasa-hostd. Anything unknown stays as it
// is, and becomes "internal error" for the person and a line in the log.
func fromHost(err error) error {
	if err == nil {
		return nil
	}
	if status.Code(err) == codes.Unavailable {
		return ErrHostDown
	}
	for _, d := range status.Convert(err).Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if !ok {
			continue
		}
		switch info.GetReason() {
		case "CREDENTIALS_DAMAGED":
			return ErrDamaged
		case "ALREADY_CLAIMED":
			return ErrClaimed
		case "PASSWORD_TOO_SHORT":
			return ErrPasswordTooShort
		case "PASSWORD_TOO_LONG":
			return ErrPasswordTooLong
		case "PASSWORD_COMMON":
			return ErrPasswordCommon
		case "UPDATE_OPEN":
			return ErrUpdating
		case "LOCKED":
			return &Error{Code: ErrWait.Code, Wait: time.Minute}
		}
	}
	return err
}

// hostSays reports whether acasa-hostd refused for this reason.
func hostSays(err error, reason string) bool {
	for _, d := range status.Convert(err).Details() {
		if info, ok := d.(*errdetails.ErrorInfo); ok && info.GetReason() == reason {
			return true
		}
	}
	return false
}
