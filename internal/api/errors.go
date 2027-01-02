package api

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/validation"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/appstore"
	"github.com/acasaorg/acasa/internal/notifications"
	"github.com/acasaorg/acasa/internal/pairing"
	"github.com/acasaorg/acasa/internal/remoteaccess"
	"github.com/acasaorg/acasa/internal/selfupdate"
	"github.com/acasaorg/acasa/internal/settings"
)

// Problem is the body of every answer that isn't a success. The apps turn the
// code into a sentence in the person's language.
type Problem struct {
	Code              string   `json:"code" doc:"What went wrong, such as name_taken. New ones appear over time: for an unknown code, an app shows a general message"`
	RetryAfterSeconds int      `json:"retry_after_seconds,omitzero" doc:"How long to wait before trying again"`
	Details           []string `json:"details,omitempty" doc:"For developers: which part of the request is wrong. Never shown to people"`

	status int
}

// Error implements error.
func (p *Problem) Error() string { return p.Code }

// GetStatus implements huma.StatusError.
func (p *Problem) GetStatus() int { return p.status }

// GetHeaders implements huma.HeadersError.
func (p *Problem) GetHeaders() http.Header {
	h := http.Header{}
	if p.RetryAfterSeconds > 0 {
		h.Set("Retry-After", strconv.Itoa(p.RetryAfterSeconds))
	}
	return h
}

// Huma keeps this in a variable for the whole program.
func init() { //nolint:gochecknoinits // must be set before the first route, also in tests
	huma.NewError = newProblem
}

// newProblem makes the errors that Huma finds itself. Its own form would repeat
// the wrong value, which may be a password.
func newProblem(status int, message string, errs ...error) huma.StatusError {
	if status >= http.StatusInternalServerError {
		slog.Error("a request failed", "message", message, "error", errors.Join(errs...))
		return &Problem{status: status, Code: "internal_error"}
	}
	p := &Problem{status: status, Code: "bad_request"}
	switch status {
	case http.StatusRequestEntityTooLarge:
		p.Code = "too_large"
	case http.StatusRequestTimeout:
		p.Code = "too_slow"
	}
	for _, err := range errs {
		var d huma.ErrorDetailer
		if errors.As(err, &d) {
			// These two would repeat a part of the request.
			switch detail := d.ErrorDetail(); {
			case status == http.StatusBadRequest:
				p.Details = append(p.Details, "the request isn't valid JSON")
			case detail.Message == validation.MsgUnexpectedProperty:
				p.Details = append(p.Details, detail.Message)
			default:
				p.Details = append(p.Details, detail.Location+": "+detail.Message)
			}
		}
	}
	if len(p.Details) == 0 && message != "" {
		p.Details = []string{message}
	}
	return p
}

// Only signed_out has the status 401, so an app can show the sign-in page for
// every 401 without looking at the code.
var statuses = map[string]int{
	accounts.ErrSignedOut.Code:            http.StatusUnauthorized,
	accounts.ErrTooManyCookies.Code:       http.StatusBadRequest,
	accounts.ErrWrongPassword.Code:        http.StatusForbidden,
	accounts.ErrPasswordExpired.Code:      http.StatusForbidden,
	accounts.ErrWrongCode.Code:            http.StatusForbidden,
	accounts.ErrNotFound.Code:             http.StatusNotFound,
	accounts.ErrNameTaken.Code:            http.StatusConflict,
	accounts.ErrIsAdmin.Code:              http.StatusConflict,
	accounts.ErrClaimed.Code:              http.StatusConflict,
	accounts.ErrWait.Code:                 http.StatusTooManyRequests,
	accounts.ErrBusy.Code:                 http.StatusServiceUnavailable,
	accounts.ErrDamaged.Code:              http.StatusServiceUnavailable,
	accounts.ErrHostDown.Code:             http.StatusServiceUnavailable,
	accounts.ErrUpdating.Code:             http.StatusServiceUnavailable,
	notifications.ErrChannelNotFound.Code: http.StatusNotFound,
	notifications.ErrAlertNotFound.Code:   http.StatusNotFound,
	notifications.ErrInvalidChannel.Code:  http.StatusUnprocessableEntity,
	notifications.ErrInvalidAlert.Code:    http.StatusUnprocessableEntity,
	notifications.ErrDeliveryFailed.Code:  http.StatusBadGateway,
	selfupdate.ErrChanged.Code:            http.StatusConflict,
	selfupdate.ErrNoSpace.Code:            http.StatusConflict,
	selfupdate.ErrUntrusted.Code:          http.StatusConflict,
	selfupdate.ErrUnreachable.Code:        http.StatusServiceUnavailable,
}

// problem translates the error of a feature.
func problem(err error) error {
	var e *accounts.Error
	var ne *notifications.Error
	var se *settings.Error
	var ae *appstore.Error
	var re *remoteaccess.Error
	var pw *pairing.WaitError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &e):
		status, ok := statuses[e.Code]
		if !ok {
			status = http.StatusUnprocessableEntity // something in the request isn't good enough
		}
		return &Problem{status: status, Code: e.Code, RetryAfterSeconds: int(math.Ceil(e.Wait.Seconds()))}
	case errors.As(err, &ne):
		status, ok := statuses[ne.Code]
		if !ok {
			status = http.StatusUnprocessableEntity
		}
		return &Problem{status: status, Code: ne.Code}
	case errors.As(err, &se):
		return &Problem{status: http.StatusUnprocessableEntity, Code: se.Code}
	case errors.As(err, &re):
		status := http.StatusUnprocessableEntity
		switch re.Code {
		case remoteaccess.ErrProviderSocketMissing.Code:
			status = http.StatusServiceUnavailable
		case remoteaccess.ErrProviderPlanned.Code:
			status = http.StatusNotImplemented
		}
		var details []string
		if re.Message != "" {
			details = []string{re.Message}
		}
		return &Problem{status: status, Code: re.Code, Details: details}
	case errors.As(err, &ae):
		status := http.StatusUnprocessableEntity
		switch ae.Code {
		case appstore.ErrNotFound.Code:
			status = http.StatusNotFound
		case appstore.ErrAlreadyInstalled.Code, appstore.ErrNoRollback.Code, appstore.ErrBusy.Code, appstore.ErrNotInstalled.Code, appstore.ErrNotAvailable.Code, appstore.ErrNoUpdate.Code:
			status = http.StatusConflict
		case appstore.ErrSetupUnavailable.Code:
			status = http.StatusNotImplemented
		case appstore.ErrListUnreachable.Code, appstore.ErrListUntrusted.Code, accounts.ErrHostDown.Code:
			status = http.StatusServiceUnavailable
		}
		var details []string
		if ae.Message != "" {
			details = []string{ae.Message}
		}
		return &Problem{status: status, Code: ae.Code, Details: details}
	case errors.As(err, &pw):
		return &Problem{status: http.StatusTooManyRequests, Code: "too_many_attempts", RetryAfterSeconds: int(math.Ceil(pw.Wait.Seconds()))}
	case errors.Is(err, pairing.ErrPairingNotFound):
		return &Problem{status: http.StatusNotFound, Code: "pairing_not_found"}
	case errors.Is(err, pairing.ErrPairingExpired):
		return &Problem{status: http.StatusGone, Code: "pairing_expired"}
	case errors.Is(err, pairing.ErrInvalidDevice):
		return &Problem{status: http.StatusUnprocessableEntity, Code: "invalid_device_name"}
	case errors.Is(err, pairing.ErrDeviceNotFound):
		return &Problem{status: http.StatusNotFound, Code: "device_not_found"}
	case errors.Is(err, pairing.ErrTooManyPairings):
		return &Problem{status: http.StatusTooManyRequests, Code: "too_many_pairings"}
	case errors.Is(err, pairing.ErrMaxDevices):
		return &Problem{status: http.StatusConflict, Code: "max_devices_reached"}
	case errors.Is(err, pairing.ErrInvalidURL):
		return &Problem{status: http.StatusUnprocessableEntity, Code: "invalid_pairing_url"}
	case errors.Is(err, pairing.ErrProofRequired):
		return &Problem{status: http.StatusForbidden, Code: "wrong_name_or_password"}
	case errors.Is(err, pairing.ErrCertUnavailable):
		return &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
	case errors.Is(err, context.Canceled): // the app went away, and nobody reads this
		return &Problem{status: http.StatusServiceUnavailable, Code: "canceled"}
	}
	return err // newProblem logs it
}
