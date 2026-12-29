package pairing

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/hostd/hostdv1"
)

func okProof(context.Context) (func(context.Context, *sql.Tx) error, error) {
	return nil, nil
}

func openPairingDB(t *testing.T) (*database.DB, ServerCert) {
	t.Helper()
	dir := t.TempDir()
	cert, err := LoadOrCreateServerCert(filepath.Join(dir, "certs"), "acasa", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !hexSHA256Re.MatchString(cert.SPKIFingerprintSHA256) {
		t.Fatalf("invalid SPKI fingerprint: %q", cert.SPKIFingerprintSHA256)
	}
	d, err := database.Open(t.Context(), filepath.Join(dir, "acasa.db"), db.Migrations())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d, cert
}

func seedAccount(t *testing.T, d *database.DB, id, name string) {
	t.Helper()
	if err := d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(),
			`INSERT INTO accounts (id, name, name_key, role, created_at) VALUES (?, ?, ?, 'member', ?)`,
			id, name, strings.ToLower(name), time.Now().UnixMilli(),
		)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSQLitePersistenceRestartConcurrencyAndRateLimit(t *testing.T) {
	d, cert := openPairingDB(t)
	seedAccount(t, d, "acc-alice", "alice")
	seedAccount(t, d, "acc-bob", "bob")

	mgr, err := NewManagerWithDB(d, cert)
	if err != nil {
		t.Fatal(err)
	}
	var clock atomic.Int64
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	clock.Store(base.UnixNano())
	mgr.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	// Missing proof verifier MUST be rejected (never silently skipped).
	if _, err := mgr.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "", nil); !errors.Is(err, ErrProofRequired) {
		t.Fatalf("nil proof err = %v, want ErrProofRequired", err)
	}

	// Proof check runs inside StartPairingCtx; failure creates no session.
	proofErr := errors.New("wrong password")
	if _, err := mgr.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "", func(context.Context) (func(context.Context, *sql.Tx) error, error) {
		return nil, proofErr
	}); !errors.Is(err, proofErr) {
		t.Fatalf("expected proof error, got %v", err)
	}

	sess, err := mgr.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "https://home.ts.net", okProof)
	if err != nil {
		t.Fatalf("StartPairingCtx: %v", err)
	}
	if sess.QR.SPKIFingerprintSHA256 != cert.SPKIFingerprintSHA256 {
		t.Fatalf("QR SPKI = %q, want %q", sess.QR.SPKIFingerprintSHA256, cert.SPKIFingerprintSHA256)
	}

	// Cross-account poll is refused.
	if _, err := mgr.PollPairingCtx(t.Context(), sess.SessionID, "acc-bob"); !errors.Is(err, ErrPairingNotFound) {
		t.Fatalf("cross-account poll = %v, want ErrPairingNotFound", err)
	}
	// Pending poll stays pending.
	pending, err := mgr.PollPairingCtx(t.Context(), sess.SessionID, "acc-alice")
	if err != nil || pending.State != "pending" {
		t.Fatalf("pending poll = %+v, %v", pending, err)
	}

	// 10 concurrent claims race on the SAME single-use SQLite code: EXACTLY 1 wins.
	var (
		wg    sync.WaitGroup
		wins  atomic.Int32
		winMu sync.Mutex
		dev1  Device
		tok1  string
	)
	start := make(chan struct{})
	for range 10 {
		wg.Go(func() {
			<-start
			dev, tok, cerr := mgr.ClaimPairingFrom(t.Context(), "192.168.1.50", sess.QR.Code, "Alice Phone")
			if cerr == nil {
				wins.Add(1)
				winMu.Lock()
				dev1, tok1 = dev, tok
				winMu.Unlock()
			}
		})
	}
	close(start)
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("concurrent SQLite claims won = %d, want 1", wins.Load())
	}

	// Raw token and pairing code must NEVER appear in the database.
	var tokenHashLen int
	if err := d.Read().QueryRowContext(t.Context(), `SELECT length(token_hash) FROM devices WHERE id = ?`, dev1.ID).Scan(&tokenHashLen); err != nil || tokenHashLen != 32 {
		t.Fatalf("token_hash len = %d, err = %v", tokenHashLen, err)
	}

	// Poll observes claimed device and cleans up the pairing_sessions row.
	claimed, err := mgr.PollPairingCtx(t.Context(), sess.SessionID, "acc-alice")
	if err != nil || claimed.State != "claimed" || claimed.Device == nil || claimed.Device.ID != dev1.ID {
		t.Fatalf("claimed poll = %+v, %v", claimed, err)
	}
	if _, err := mgr.PollPairingCtx(t.Context(), sess.SessionID, "acc-alice"); !errors.Is(err, ErrPairingNotFound) {
		t.Fatalf("second poll after claim = %v, want ErrPairingNotFound", err)
	}

	// Simulate acasad restart: brand-new Manager backed by the same SQLite DB.
	mgr2, err := NewManagerWithDB(d, cert)
	if err != nil {
		t.Fatal(err)
	}
	mgr2.now = mgr.now

	authDev, err := mgr2.AuthenticateDeviceCtx(t.Context(), tok1)
	if err != nil || authDev.ID != dev1.ID || authDev.AccountID != "acc-alice" {
		t.Fatalf("device did not survive restart: %+v, %v", authDev, err)
	}
	list, err := mgr2.ListDevicesCtx(t.Context(), "acc-alice")
	if err != nil || len(list) != 1 || list[0].ID != dev1.ID {
		t.Fatalf("list after restart = %+v, %v", list, err)
	}

	// Expired session deletion commits on ClaimPairingFrom AND counts toward per-IP rate limit.
	expSess, err := mgr2.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "", okProof)
	if err != nil {
		t.Fatal(err)
	}
	clock.Store(base.Add(PairingLifetime + time.Second).UnixNano())
	if _, _, err := mgr2.ClaimPairingFrom(t.Context(), "10.0.0.99", expSess.QR.Code, "Late"); !errors.Is(err, ErrPairingExpired) {
		t.Fatalf("expired claim err = %v, want ErrPairingExpired", err)
	}
	// Session row was actually deleted & committed (not rolled back), so a second probe returns ErrPairingNotFound.
	if _, _, err := mgr2.ClaimPairingFrom(t.Context(), "10.0.0.99", expSess.QR.Code, "Late 2"); !errors.Is(err, ErrPairingNotFound) {
		t.Fatalf("second expired claim err = %v, want ErrPairingNotFound (row should be deleted)", err)
	}

	// Per-IP rate limiting: 3 more wrong codes (total 5 including the 2 expired probes) lock out that IP.
	sess2, err := mgr2.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "", okProof)
	if err != nil {
		t.Fatal(err)
	}
	for range claimFreeAttempts - 2 {
		if _, _, err := mgr2.ClaimPairingFrom(t.Context(), "10.0.0.99", "wrong-code", "Attacker"); !errors.Is(err, ErrPairingNotFound) {
			t.Fatalf("expected ErrPairingNotFound, got %v", err)
		}
	}
	var waitErr *WaitError
	if _, _, err := mgr2.ClaimPairingFrom(t.Context(), "10.0.0.99", sess2.QR.Code, "Attacker"); !errors.As(err, &waitErr) || waitErr.Wait <= 0 {
		t.Fatalf("expected WaitError after 5 failed claims, got %v", err)
	}
	// Another IP is NOT blocked and can claim validly.
	dev2, tok2, err := mgr2.ClaimPairingFrom(t.Context(), "10.0.0.5", sess2.QR.Code, "Alice Tablet")
	if err != nil {
		t.Fatalf("clean IP claim failed: %v", err)
	}

	// Degraded cert-less manager still lists and revokes existing devices, while refusing new QR sessions.
	noCertMgr, err := NewManagerWithoutCert(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := noCertMgr.StartPairingCtx(t.Context(), "acc-alice", "https://acasa.local:8443", "", okProof); !errors.Is(err, ErrCertUnavailable) {
		t.Fatalf("no-cert StartPairingCtx err = %v, want ErrCertUnavailable", err)
	}
	if listed, err := noCertMgr.ListDevicesCtx(t.Context(), "acc-alice"); err != nil || len(listed) != 2 {
		t.Fatalf("no-cert ListDevicesCtx = %+v, %v", listed, err)
	}

	// Revoking dev1 works immediately and leaves dev2 intact; cross-account revoke fails.
	if err := noCertMgr.RevokeDeviceCtx(t.Context(), "acc-bob", dev1.ID); !errors.Is(err, ErrDeviceNotFound) {
		t.Fatalf("cross-account revoke = %v, want ErrDeviceNotFound", err)
	}
	if err := noCertMgr.RevokeDeviceCtx(t.Context(), "acc-alice", dev1.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr2.AuthenticateDeviceCtx(t.Context(), tok1); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked device still authenticated: %v", err)
	}
	if _, err := mgr2.AuthenticateDeviceCtx(t.Context(), tok2); err != nil {
		t.Fatalf("second device broken after revoking first: %v", err)
	}

	// Deleting the account cascades and deletes all remaining devices and sessions.
	if err := d.Write(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.ExecContext(t.Context(), `DELETE FROM accounts WHERE id = 'acc-alice'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr2.AuthenticateDeviceCtx(t.Context(), tok2); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("device survived account deletion (dev2=%s): %v", dev2.ID, err)
	}
}

func TestPasswordChangeMustChangeAndTOCTOURevocation(t *testing.T) {
	d, cert := openPairingDB(t)
	acctSvc := accounts.New(d, hostdv1.NewHostServiceClient(nil))
	mgr, err := NewManagerWithDB(d, cert)
	if err != nil {
		t.Fatal(err)
	}

	const firstPass = "first-unique-pass-1234"
	const secondPass = "second-unique-pass-5678"
	const thirdPass = "third-unique-pass-9012"
	ion, err := acctSvc.CreateMember(t.Context(), "Ion", "127.0.0.1", firstPass)
	if err != nil {
		t.Fatal(err)
	}
	// Member with must_change_password=1 MUST be rejected by VerifyPassword.
	if _, err := acctSvc.VerifyPassword(t.Context(), ion, "127.0.0.1", firstPass); !errors.Is(err, accounts.ErrWrongPassword) {
		t.Fatalf("VerifyPassword allowed must_change_password account: %v", err)
	}

	// Member signs in and sets their own password (clears must_change_password).
	tok, err := acctSvc.SignIn(t.Context(), "Ion", "127.0.0.1", firstPass, "browser")
	if err != nil {
		t.Fatal(err)
	}
	sess, err := acctSvc.Authenticate(t.Context(), tok)
	if err != nil {
		t.Fatal(err)
	}
	if err := acctSvc.ChangePassword(t.Context(), sess, "127.0.0.1", firstPass, secondPass); err != nil {
		t.Fatal(err)
	}
	sess, err = acctSvc.Authenticate(t.Context(), tok)
	if err != nil {
		t.Fatal(err)
	}

	// Pair a phone and leave one pending QR session open.
	ps, err := mgr.StartPairingCtx(t.Context(), ion.ID, "https://acasa.local:8443", "", func(ctx context.Context) (func(context.Context, *sql.Tx) error, error) {
		return acctSvc.VerifyPassword(ctx, sess.Account, "127.0.0.1", secondPass)
	})
	if err != nil {
		t.Fatal(err)
	}
	_, devTok, err := mgr.ClaimPairingFrom(t.Context(), "192.168.1.20", ps.QR.Code, "Ion Phone")
	if err != nil {
		t.Fatal(err)
	}
	pendingSess, err := mgr.StartPairingCtx(t.Context(), ion.ID, "https://acasa.local:8443", "", okProof)
	if err != nil {
		t.Fatal(err)
	}

	// TOCTOU test: verify password succeeds, then admin resets password BEFORE StartPairingCtx commits.
	if _, err := mgr.StartPairingCtx(t.Context(), ion.ID, "https://acasa.local:8443", "", func(ctx context.Context) (func(context.Context, *sql.Tx) error, error) {
		confirm, verr := acctSvc.VerifyPassword(ctx, sess.Account, "127.0.0.1", secondPass)
		if verr != nil {
			return nil, verr
		}
		// Admin resets Ion's password while Argon2id just finished!
		if rerr := acctSvc.SetFirstPassword(ctx, ion.ID, "127.0.0.1", thirdPass); rerr != nil {
			return nil, rerr
		}
		return confirm, nil
	}); !errors.Is(err, accounts.ErrWrongPassword) {
		t.Fatalf("TOCTOU password reset did not abort StartPairingCtx: %v", err)
	}

	// SetFirstPassword also revoked BOTH the paired phone AND pending QR code.
	if _, err := mgr.AuthenticateDeviceCtx(t.Context(), devTok); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("paired phone survived password reset: %v", err)
	}
	if _, _, err := mgr.ClaimPairingFrom(t.Context(), "192.168.1.20", pendingSess.QR.Code, "Sneaky Phone"); !errors.Is(err, ErrPairingNotFound) {
		t.Fatalf("pending pairing code survived password reset: %v", err)
	}
}
