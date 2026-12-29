package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDevicePairingAPIFlowAuthRateLimitAndIsolation(t *testing.T) {
	s, ana, ion, _ := family(t)

	// Unauthenticated callers cannot start pairing, poll, list, or revoke devices.
	s.want(s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/start",
		body:   fields("password", anaPassword, "local_url", "https://acasa.local:8443"),
	}), http.StatusUnauthorized, "signed_out")
	s.want(s.send(request{method: http.MethodGet, path: "/api/v1/devices"}), http.StatusUnauthorized, "signed_out")

	// Wrong password is refused inside StartPairingCtx.
	s.want(s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/start",
		token:  ana,
		body:   fields("password", otherPassword, "local_url", "https://acasa.local:8443"),
	}), http.StatusForbidden, "wrong_name_or_password")

	// Plain HTTP local_url is rejected.
	s.want(s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/start",
		token:  ana,
		body:   fields("password", anaPassword, "local_url", "http://acasa.local:8080"),
	}), http.StatusUnprocessableEntity, "invalid_pairing_url")

	// Start pairing with valid password and HTTPS URLs.
	started := s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/start",
		token:  ana,
		body:   fields("password", anaPassword, "local_url", "https://acasa.local:8443", "remote_url", "https://home.ts.net"),
	})
	s.want(started, http.StatusOK, "")
	var ps PairingSession
	if err := json.Unmarshal(started.Body.Bytes(), &ps); err != nil {
		t.Fatal(err)
	}
	if ps.SessionID == "" || ps.QR.Code == "" || ps.QR.CertFingerprintSHA256 == "" || ps.QR.SPKIFingerprintSHA256 == "" {
		t.Fatalf("incomplete pairing session: %+v", ps)
	}

	// Cross-account polling by Ion is refused with 404.
	s.want(s.send(request{
		method: http.MethodGet,
		path:   "/api/v1/auth/device/poll/" + ps.SessionID,
		token:  ion,
	}), http.StatusNotFound, "pairing_not_found")

	// Pending poll by Ana succeeds.
	poll1 := s.send(request{
		method: http.MethodGet,
		path:   "/api/v1/auth/device/poll/" + ps.SessionID,
		token:  ana,
	})
	s.want(poll1, http.StatusOK, "")
	if poll1.json["state"] != "pending" {
		t.Fatalf("poll1 = %s", poll1.Body.String())
	}

	// Unauthenticated companion phone claims the pairing code.
	claimed := s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/claim",
		body:   fields("code", ps.QR.Code, "device_name", "Ana's Pixel"),
	})
	s.want(claimed, http.StatusOK, "")
	var cd ClaimedDevice
	if err := json.Unmarshal(claimed.Body.Bytes(), &cd); err != nil {
		t.Fatal(err)
	}
	if cd.Device.ID == "" || cd.Device.Name != "Ana's Pixel" || !strings.HasPrefix(cd.Token, "acasa_dev_") {
		t.Fatalf("unexpected claimed device: %+v", cd)
	}

	// Replaying the same code fails with 404.
	s.want(s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/claim",
		body:   fields("code", ps.QR.Code, "device_name", "Replay"),
	}), http.StatusNotFound, "pairing_not_found")

	// Poll observes claimed state and device metadata.
	poll2 := s.send(request{
		method: http.MethodGet,
		path:   "/api/v1/auth/device/poll/" + ps.SessionID,
		token:  ana,
	})
	s.want(poll2, http.StatusOK, "")
	var pollStatus PairingPollStatus
	if err := json.Unmarshal(poll2.Body.Bytes(), &pollStatus); err != nil {
		t.Fatal(err)
	}
	if pollStatus.State != "claimed" || pollStatus.Device == nil || pollStatus.Device.ID != cd.Device.ID {
		t.Fatalf("poll2 = %+v", pollStatus)
	}

	// Ana sees her device without the token; Ion sees no devices and cannot revoke Ana's.
	anaDevs := s.send(request{method: http.MethodGet, path: "/api/v1/devices", token: ana})
	s.want(anaDevs, http.StatusOK, "")
	if strings.Contains(anaDevs.Body.String(), cd.Token) {
		t.Fatalf("device list leaked bearer token")
	}
	var devs []PairedDevice
	if err := json.Unmarshal(anaDevs.Body.Bytes(), &devs); err != nil || len(devs) != 1 || devs[0].ID != cd.Device.ID {
		t.Fatalf("ana devices = %+v, err = %v", devs, err)
	}
	ionDevs := s.send(request{method: http.MethodGet, path: "/api/v1/devices", token: ion})
	s.want(ionDevs, http.StatusOK, "")
	if strings.TrimSpace(ionDevs.Body.String()) != "[]" {
		t.Fatalf("ion saw devices: %s", ionDevs.Body.String())
	}
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/devices/" + cd.Device.ID, token: ion}), http.StatusNotFound, "device_not_found")

	// Ana revokes her device immediately.
	s.want(s.send(request{method: http.MethodDelete, path: "/api/v1/devices/" + cd.Device.ID, token: ana}), http.StatusNoContent, "")
	if _, err := s.routes.Pairing.AuthenticateDeviceCtx(t.Context(), cd.Token); err == nil {
		t.Fatalf("revoked device token still authenticated")
	}

	// Rate limit on /api/v1/auth/device/claim: 4 more wrong attempts (1 replay already happened) -> 6th gets 429 + Retry-After.
	for range 4 {
		s.want(s.send(request{
			method: http.MethodPost,
			path:   "/api/v1/auth/device/claim",
			body:   fields("code", "bad-code", "device_name", "Guess"),
		}), http.StatusNotFound, "pairing_not_found")
	}
	throttled := s.send(request{
		method: http.MethodPost,
		path:   "/api/v1/auth/device/claim",
		body:   fields("code", "bad-code", "device_name", "Guess"),
	})
	s.want(throttled, http.StatusTooManyRequests, "too_many_attempts")
	if throttled.Header().Get("Retry-After") == "" {
		t.Fatalf("missing Retry-After header on throttled claim")
	}
}
