package api

import (
	"context"
	"database/sql"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/pairing"
)

// PairedDevice is one named companion device linked to the caller's account.
type PairedDevice struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

// PairingQR is the payload encoded into the short-lived pairing QR code.
type PairingQR struct {
	Version               int       `json:"v"`
	Code                  string    `json:"code" doc:"Single-use pairing code. Shown once and never logged"`
	CertFingerprintSHA256 string    `json:"cert_sha256" doc:"SHA-256 DER fingerprint of the server certificate"`
	SPKIFingerprintSHA256 string    `json:"spki_sha256,omitempty" doc:"SHA-256 SubjectPublicKeyInfo fingerprint of the server public key"`
	LocalURL              string    `json:"local_url" doc:"Server HTTPS address on the home network"`
	RemoteURL             string    `json:"remote_url,omitempty" doc:"Optional remote HTTPS address"`
	ExpiresAt             time.Time `json:"expires_at"`
}

// PairingSession is returned when starting a QR pairing flow.
type PairingSession struct {
	SessionID string    `json:"session_id"`
	QR        PairingQR `json:"qr"`
}

// PairingPollStatus reports the state of a pairing session to the web interface.
type PairingPollStatus struct {
	State  string        `json:"state" enum:"pending,claimed,expired"`
	Device *PairedDevice `json:"device,omitempty"`
}

// ClaimedDevice is returned once to the phone when claiming a valid pairing code.
type ClaimedDevice struct {
	Device PairedDevice `json:"device"`
	Token  string       `json:"token" doc:"Per-device bearer token. Returned once and never stored in plain text"`
}

type startDevicePairingRequest struct {
	Password  string `json:"password" maxLength:"1024" doc:"Caller's current password, verified before generating a QR code"`
	LocalURL  string `json:"local_url" maxLength:"256" doc:"Server HTTPS address on the home network"`
	RemoteURL string `json:"remote_url,omitempty" maxLength:"256" doc:"Optional remote HTTPS address"`
}

type claimDevicePairingRequest struct {
	Code       string `json:"code" maxLength:"128" doc:"Single-use pairing code from the QR code"`
	DeviceName string `json:"device_name" maxLength:"64" doc:"Human-readable name for the paired device"`
}

func toPairedDevice(d pairing.Device) PairedDevice {
	return PairedDevice{
		ID:         d.ID,
		Name:       d.Name,
		CreatedAt:  d.CreatedAt,
		LastUsedAt: d.LastUsedAt,
	}
}

func addPairing(r *routes) {
	add(r, signedIn, huma.Operation{
		OperationID: "start-device-pairing",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/device/start",
		Summary:     "Start a short-lived QR pairing session after verifying the caller's password",
	}, func(ctx context.Context, in *struct{ Body startDevicePairingRequest }) (*struct{ Body PairingSession }, error) {
		if r.Pairing == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
		}
		c := callerOf(ctx)
		me := c.session.Account
		sess, err := r.Pairing.StartPairingCtx(ctx, me.ID, in.Body.LocalURL, in.Body.RemoteURL, func(vctx context.Context) (func(context.Context, *sql.Tx) error, error) {
			return r.Accounts.VerifyPassword(vctx, me, c.address, in.Body.Password)
		})
		if err != nil {
			return nil, err
		}
		return &struct{ Body PairingSession }{
			Body: PairingSession{
				SessionID: sess.SessionID,
				QR: PairingQR{
					Version:               sess.QR.Version,
					Code:                  sess.QR.Code,
					CertFingerprintSHA256: sess.QR.CertFingerprintSHA256,
					SPKIFingerprintSHA256: sess.QR.SPKIFingerprintSHA256,
					LocalURL:              sess.QR.LocalURL,
					RemoteURL:             sess.QR.RemoteURL,
					ExpiresAt:             sess.QR.ExpiresAt,
				},
			},
		}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "poll-device-pairing",
		Method:      http.MethodGet,
		Path:        "/api/v1/auth/device/poll/{id}",
		Summary:     "Check whether a QR pairing session is pending, claimed, or expired",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id" maxLength:"64"`
	},
	) (*struct{ Body PairingPollStatus }, error) {
		if r.Pairing == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
		}
		me := callerOf(ctx).session.Account
		st, err := r.Pairing.PollPairingCtx(ctx, in.ID, me.ID)
		if err != nil {
			return nil, err
		}
		out := PairingPollStatus{State: st.State}
		if st.Device != nil {
			d := toPairedDevice(*st.Device)
			out.Device = &d
		}
		return &struct{ Body PairingPollStatus }{Body: out}, nil
	})

	add(r, everybody, huma.Operation{
		OperationID: "claim-device-pairing",
		Method:      http.MethodPost,
		Path:        "/api/v1/auth/device/claim",
		Summary:     "Exchange a scanned single-use pairing code for a per-device bearer token",
	}, func(ctx context.Context, in *struct{ Body claimDevicePairingRequest }) (*struct{ Body ClaimedDevice }, error) {
		if r.Pairing == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
		}
		dev, rawToken, err := r.Pairing.ClaimPairingFrom(ctx, callerOf(ctx).address, in.Body.Code, in.Body.DeviceName)
		if err != nil {
			return nil, err
		}
		return &struct{ Body ClaimedDevice }{
			Body: ClaimedDevice{
				Device: toPairedDevice(dev),
				Token:  rawToken,
			},
		}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "list-devices",
		Method:      http.MethodGet,
		Path:        "/api/v1/devices",
		Summary:     "List the caller's paired companion devices",
	}, func(ctx context.Context, _ *none) (*struct{ Body []PairedDevice }, error) {
		if r.Pairing == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
		}
		me := callerOf(ctx).session.Account
		list, err := r.Pairing.ListDevicesCtx(ctx, me.ID)
		if err != nil {
			return nil, err
		}
		out := make([]PairedDevice, len(list))
		for i, d := range list {
			out[i] = toPairedDevice(d)
		}
		return &struct{ Body []PairedDevice }{Body: out}, nil
	})

	add(r, signedIn, huma.Operation{
		OperationID: "revoke-device",
		Method:      http.MethodDelete,
		Path:        "/api/v1/devices/{id}",
		Summary:     "Immediately revoke one of the caller's paired companion devices",
	}, func(ctx context.Context, in *struct {
		ID string `path:"id" maxLength:"64"`
	},
	) (*struct{}, error) {
		if r.Pairing == nil {
			return nil, &Problem{status: http.StatusServiceUnavailable, Code: "pairing_unavailable"}
		}
		me := callerOf(ctx).session.Account
		if err := r.Pairing.RevokeDeviceCtx(ctx, me.ID, in.ID); err != nil {
			return nil, err
		}
		return nil, nil
	})
}
