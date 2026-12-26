package passkey

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const (
	testAdminID  = "AAAAAAAAAAAAAAAAAAAAAAAAAA"
	testMemberID = "BBBBBBBBBBBBBBBBBBBBBBBBBB"
)

func makeES256Key(t *testing.T) (*ecdsa.PrivateKey, []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey P-256: %v", err)
	}
	ecdhKey, err := priv.ECDH()
	if err != nil {
		t.Fatalf("ECDH: %v", err)
	}
	return priv, ecdhKey.PublicKey().Bytes()
}

func makeAuthData(rpID string, flags byte, signCount uint32, ext ...byte) []byte {
	rpHash := sha256.Sum256([]byte(rpID))
	out := make([]byte, 37+len(ext))
	copy(out[0:32], rpHash[:])
	out[32] = flags
	binary.BigEndian.PutUint32(out[33:37], signCount)
	copy(out[37:], ext)
	return out
}

func signES256Assertion(t *testing.T, priv *ecdsa.PrivateKey, ch Challenge, credID string, flags byte, signCount uint32) Assertion {
	t.Helper()
	cdJSON, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   ch.ChallengeB64,
		"origin":      ch.Origin,
		"crossOrigin": false,
	})
	authData := makeAuthData(ch.RPID, flags, signCount)
	clientHash := sha256.Sum256(cdJSON)
	msg := append(append([]byte(nil), authData...), clientHash[:]...)
	digest := sha256.Sum256(msg)
	sig, err := ecdsa.SignASN1(rand.Reader, priv, digest[:])
	if err != nil {
		t.Fatalf("SignASN1: %v", err)
	}
	return Assertion{
		ChallengeID:       ch.ID,
		CredentialID:      credID,
		ClientDataJSON:    cdJSON,
		AuthenticatorData: authData,
		Signature:         sig,
	}
}

func signEdDSAAssertionRaw(priv ed25519.PrivateKey, chID, credID string, cdJSON, authData []byte) Assertion {
	clientHash := sha256.Sum256(cdJSON)
	msg := append(append([]byte(nil), authData...), clientHash[:]...)
	sig := ed25519.Sign(priv, msg)
	return Assertion{
		ChallengeID:       chID,
		CredentialID:      credID,
		ClientDataJSON:    cdJSON,
		AuthenticatorData: authData,
		Signature:         sig,
	}
}

func signEdDSAAssertion(t *testing.T, priv ed25519.PrivateKey, ch Challenge, credID string, flags byte, signCount uint32) Assertion {
	t.Helper()
	cdJSON, _ := json.Marshal(map[string]any{
		"type":        "webauthn.get",
		"challenge":   ch.ChallengeB64,
		"origin":      ch.Origin,
		"crossOrigin": false,
	})
	authData := makeAuthData(ch.RPID, flags, signCount)
	return signEdDSAAssertionRaw(priv, ch.ID, credID, cdJSON, authData)
}

func TestValidateRPIDAndOriginHardening(t *testing.T) {
	badOrigins := [][2]string{
		{"http://acasa.tailnet.ts.net", "acasa.tailnet.ts.net"},
		{"https://127.0.0.1", "127.0.0.1"},
		{"https://127.0.0.0x1", "127.0.0.0x1"},
		{"https://[::1]", "::1"},
		{"https://acasa.local", "acasa.local"},
		{"https://home.arpa", "home.arpa"},
		{"https://my.home.arpa", "my.home.arpa"},
		{"https://acasa.onion", "acasa.onion"},
		{"https://acasa.tailnet.ts.net.", "acasa.tailnet.ts.net."},
		{"https://acasa.tailnet.ts.net:443", "acasa.tailnet.ts.net"},
		{"https://cloud.myhome.org:+8443", "cloud.myhome.org"},
		{"https://cloud.myhome.org:08443", "cloud.myhome.org"},
		{"https://cloud.myhome.org:0", "cloud.myhome.org"},
		{"https://cloud.myhome.org:65536", "cloud.myhome.org"},
		{"https://acasa.tailnet.ts.net/path", "acasa.tailnet.ts.net"},
		{"https://alice@acasa.tailnet.ts.net", "acasa.tailnet.ts.net"},
		{"https://other.tailnet.ts.net", "acasa.tailnet.ts.net"},
		{"https://ACASA.tailnet.ts.net", "acasa.tailnet.ts.net"},
	}
	for _, tc := range badOrigins {
		if err := ValidateOrigin(tc[0], tc[1]); err == nil {
			t.Fatalf("ValidateOrigin(%q, %q) succeeded, want error", tc[0], tc[1])
		}
	}
	goodOrigins := [][2]string{
		{"https://acasa.tailnet.ts.net", "acasa.tailnet.ts.net"},
		{"https://cloud.myhome.org", "cloud.myhome.org"},
		{"https://cloud.myhome.org:8443", "cloud.myhome.org"},
		{"https://xn--mnchen-3ya.de", "xn--mnchen-3ya.de"},
	}
	for _, tc := range goodOrigins {
		if err := ValidateOrigin(tc[0], tc[1]); err != nil {
			t.Fatalf("ValidateOrigin(%q, %q) unexpected err: %v", tc[0], tc[1], err)
		}
	}
}

func TestEd25519SmallOrderAndCanonicalKeyValidation(t *testing.T) {
	store := NewStore(nil)
	badHexKeys := []string{
		"0000000000000000000000000000000000000000000000000000000000000000", // order 4
		"0000000000000000000000000000000000000000000000000000000000000080", // order 4
		"0100000000000000000000000000000000000000000000000000000000000000", // identity (order 1)
		"0100000000000000000000000000000000000000000000000000000000000080", // non-canonical x=0,sign=1
		"ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // order 2 (p-1)
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a", // order 8
		"c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa", // order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05", // order 8
		"26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85", // order 8
		"edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f", // non-canonical y=p
	}
	for i, hk := range badHexKeys {
		raw, _ := hex.DecodeString(hk)
		err := store.Register(Credential{
			ID:        base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("bad-ed-%d", i))),
			AccountID: testAdminID,
			Label:     "Bad",
			RPID:      "cloud.myhome.org",
			Origin:    "https://cloud.myhome.org",
			Algorithm: AlgEdDSA,
			PublicKey: raw,
		})
		if !errors.Is(err, ErrInvalidCredential) {
			t.Fatalf("bad Ed25519 key %s err = %v, want ErrInvalidCredential", hk, err)
		}
	}

	// Non-canonical base64url credential ID (trailing newline or non-zero unused bits) MUST be rejected!
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	for _, badID := range []string{"Y3JlZA\n", "AB", "Y3JlZA=="} {
		err := store.Register(Credential{
			ID:        badID,
			AccountID: testAdminID,
			Label:     "BadID",
			RPID:      "cloud.myhome.org",
			Origin:    "https://cloud.myhome.org",
			Algorithm: AlgEdDSA,
			PublicKey: pub,
		})
		if !errors.Is(err, ErrInvalidCredential) {
			t.Fatalf("non-canonical credID %q err = %v, want ErrInvalidCredential", badID, err)
		}
	}
	// Invalid BackupState=true with BackupElig=false MUST be rejected!
	if err := store.Register(Credential{
		ID:          base64.RawURLEncoding.EncodeToString([]byte("bad-bs")),
		AccountID:   testAdminID,
		Label:       "BadBS",
		RPID:        "cloud.myhome.org",
		Origin:      "https://cloud.myhome.org",
		Algorithm:   AlgEdDSA,
		PublicKey:   pub,
		BackupState: true,
		BackupElig:  false,
	}); !errors.Is(err, ErrInvalidCredential) {
		t.Fatalf("BS&&!BE err = %v, want ErrInvalidCredential", err)
	}
}

func TestES256SignInPerAddressBindingSignCountAndPoolIsolation(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	store := NewStore(func() time.Time { return now })

	priv, pub := makeES256Key(t)
	credID := base64.RawURLEncoding.EncodeToString([]byte("cred-tailnet-1"))
	if err := store.Register(Credential{
		ID:        credID,
		AccountID: testAdminID,
		Label:     "YubiKey 5",
		RPID:      "acasa.tailnet.ts.net",
		Origin:    "https://acasa.tailnet.ts.net",
		Algorithm: AlgES256,
		PublicKey: pub,
		SignCount: 10,
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	_, mPub := makeES256Key(t)
	mCredID := base64.RawURLEncoding.EncodeToString([]byte("cred-member-1"))
	if err := store.Register(Credential{
		ID:        mCredID,
		AccountID: testMemberID,
		Label:     "Member Key",
		RPID:      "acasa.tailnet.ts.net",
		Origin:    "https://acasa.tailnet.ts.net",
		Algorithm: AlgES256,
		PublicKey: mPub,
	}); err != nil {
		t.Fatalf("Register member: %v", err)
	}

	// Sign-in flood on member MUST NOT exhaust admin step-up pool or lock out admin sign-in!
	for range 50 {
		if _, err := store.BeginSignIn(testMemberID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net", false); err != nil {
			t.Fatalf("BeginSignIn flood: %v", err)
		}
	}
	planDigest := sha256.Sum256([]byte("plan:add-admin"))
	if _, err := store.BeginStepUpPlan(testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net", "plan_isolated_1", planDigest); err != nil {
		t.Fatalf("admin step-up starved by member sign-in flood: %v", err)
	}

	// Per-address UX check.
	availTS, err := store.CheckOriginPasskeys(testAdminID, "https://acasa.tailnet.ts.net")
	if err != nil || len(availTS) != 1 || !availTS[0].WorksOnOrigin {
		t.Fatalf("CheckOriginPasskeys(tailnet) = %+v, err=%v", availTS, err)
	}
	availHome, err := store.CheckOriginPasskeys(testAdminID, "https://cloud.myhome.org")
	if err != nil || len(availHome) != 1 || availHome[0].WorksOnOrigin {
		t.Fatalf("CheckOriginPasskeys(home) = %+v, err=%v", availHome, err)
	}

	// Valid sign-in advances SignCount 10 -> 11.
	ch, err := store.BeginSignIn(testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net", false)
	if err != nil {
		t.Fatalf("BeginSignIn: %v", err)
	}
	assertion := signES256Assertion(t, priv, ch, credID, flagUserPresent, 11)
	res, err := store.VerifySignIn(assertion, testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net")
	if err != nil || res.NewSignCount != 11 || res.AccountID != testAdminID {
		t.Fatalf("VerifySignIn = %+v, err=%v", res, err)
	}

	// Replay MUST fail.
	if _, err := store.VerifySignIn(assertion, testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net"); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("replayed VerifySignIn err = %v, want ErrChallengeInvalid", err)
	}
	// Corrupted ES256 signature MUST fail.
	chBadSig, _ := store.BeginSignIn(testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net", false)
	badSig := signES256Assertion(t, priv, chBadSig, credID, flagUserPresent, 12)
	badSig.Signature[len(badSig.Signature)-1] ^= 0xff
	if _, err := store.VerifySignIn(badSig, testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net"); !errors.Is(err, ErrInvalidAssertion) {
		t.Fatalf("corrupted ES256 sig err = %v, want ErrInvalidAssertion", err)
	}

	// Cloned authenticator (signCount 11 <= stored 11, or 0 after 11) MUST fail!
	for _, sc := range []uint32{11, 0} {
		chClone, _ := store.BeginSignIn(testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net", false)
		if _, err := store.VerifySignIn(signES256Assertion(t, priv, chClone, credID, flagUserPresent, sc), testAdminID, "acasa.tailnet.ts.net", "https://acasa.tailnet.ts.net"); !errors.Is(err, ErrSignCountRollback) {
			t.Fatalf("rollback signCount=%d err = %v, want ErrSignCountRollback", sc, err)
		}
	}

	// Snapshot + Restore preserves SignCount=11 across restarts; RemoveAccount cleans up!
	snap := store.Snapshot()
	restored, err := RestoreStore(snap, func() time.Time { return now })
	if err != nil {
		t.Fatalf("RestoreStore: %v", err)
	}
	if err := restored.Remove(testAdminID, credID, false); !errors.Is(err, ErrLastAuthMethod) {
		t.Fatalf("Remove last auth method err = %v, want ErrLastAuthMethod", err)
	}
	if err := restored.RemoveAccount(testAdminID); err != nil {
		t.Fatalf("RemoveAccount: %v", err)
	}
	if avail, _ := restored.CheckOriginPasskeys(testAdminID, "https://acasa.tailnet.ts.net"); len(avail) != 0 {
		t.Fatalf("RemoveAccount left passkeys behind: %+v", avail)
	}
}

func TestEdDSAStepUpCrossCeremonyClientDataAndAuthDataHardening(t *testing.T) {
	now := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	store := NewStore(func() time.Time { return now })

	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	credID := base64.RawURLEncoding.EncodeToString([]byte("cred-ed25519-1"))
	if err := store.Register(Credential{
		ID:        credID,
		AccountID: testAdminID,
		Label:     "Touch ID",
		RPID:      "cloud.myhome.org",
		Origin:    "https://cloud.myhome.org",
		Algorithm: AlgEdDSA,
		PublicKey: pub,
	}); err != nil {
		t.Fatalf("Register EdDSA: %v", err)
	}

	planA := sha256.Sum256([]byte("plan:A"))
	planB := sha256.Sum256([]byte("plan:B"))

	// Duplicate active challenge for the same planID MUST be refused!
	ch1, err := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_disk_0001", planA)
	if err != nil {
		t.Fatalf("BeginStepUpPlan: %v", err)
	}
	if _, err := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_disk_0001", planA); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("duplicate planID challenge err = %v, want ErrChallengeInvalid", err)
	}
	// Cross-plan substitution (signing planA, verifying against planB) MUST fail AND burn ch1!
	a1 := signEdDSAAssertion(t, priv, ch1, credID, flagUserPresent|flagUserVerified, 0)
	if _, err := store.VerifyStepUpPlan(a1, testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_disk_0001", planB); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("cross-plan digest err = %v, want ErrChallengeInvalid", err)
	}

	// Cross-ceremony substitution (sign-in assertion passed to VerifyStepUpPlan) MUST fail!
	chSignIn, _ := store.BeginSignIn(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", true)
	aSignIn := signEdDSAAssertion(t, priv, chSignIn, credID, flagUserPresent|flagUserVerified, 0)
	if _, err := store.VerifyStepUpPlan(aSignIn, testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_disk_0002", planA); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("cross-ceremony substitution err = %v, want ErrChallengeInvalid", err)
	}

	// Exact expiry boundary (now == ExpiresAt) MUST fail (consistent with acasa-hostd)!
	chExp, _ := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_exp_0001", planA)
	now = chExp.ExpiresAt
	if _, err := store.VerifyStepUpPlan(signEdDSAAssertion(t, priv, chExp, credID, flagUserPresent|flagUserVerified, 0), testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_exp_0001", planA); !errors.Is(err, ErrChallengeInvalid) {
		t.Fatalf("exact expiry boundary err = %v, want ErrChallengeInvalid", err)
	}

	// Negative clientDataJSON cases: uppercase keys, crossOrigin:null, topOrigin, tokenBinding present, trailing JSON!
	badCDTemplates := []string{
		`{"TYPE":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org"}`,
		`{"type":"webauthn.create","challenge":%q,"origin":"https://cloud.myhome.org"}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org","crossOrigin":null}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org","crossOrigin":true}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org","topOrigin":"https://evil.org"}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org","tokenBinding":{"status":"present"}}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org","tokenBinding":{"status":"supported","STATUS":"present"}}`,
		`{"type":"webauthn.get","challenge":%q,"origin":"https://cloud.myhome.org"}{"extra":1}`,
	}
	for i, tmpl := range badCDTemplates {
		pid := fmt.Sprintf("plan_badcd_%03d", i)
		ch, err := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", pid, planA)
		if err != nil {
			t.Fatalf("BeginStepUpPlan(%s): %v", pid, err)
		}
		cd := []byte(fmt.Sprintf(tmpl, ch.ChallengeB64))
		ad := makeAuthData(ch.RPID, flagUserPresent|flagUserVerified, 0)
		a := signEdDSAAssertionRaw(priv, ch.ID, credID, cd, ad)
		if _, err := store.VerifyStepUpPlan(a, testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", pid, planA); !errors.Is(err, ErrInvalidAssertion) {
			t.Fatalf("badCD[%d] err = %v, want ErrInvalidAssertion", i, err)
		}
	}

	// Negative authenticatorData cases: UP=0, UV=0, AT=1, ED=0+extra, ED=1+noext, BS&&!BE, BE flipped, wrong rpIdHash!
	badAuthData := []struct {
		name string
		ad   []byte
		want error
	}{
		{"UP=0", makeAuthData("cloud.myhome.org", flagUserVerified, 0), ErrInvalidAssertion},
		{"UV=0", makeAuthData("cloud.myhome.org", flagUserPresent, 0), ErrUserVerificationRequired},
		{"AT=1", makeAuthData("cloud.myhome.org", flagUserPresent|flagUserVerified|flagAttestedData, 0, 1, 2), ErrInvalidAssertion},
		{"ED=0 trailing", makeAuthData("cloud.myhome.org", flagUserPresent|flagUserVerified, 0, 0xa0), ErrInvalidAssertion},
		{"ED=1 empty", makeAuthData("cloud.myhome.org", flagUserPresent|flagUserVerified|flagExtensionData, 0), ErrInvalidAssertion},
		{"BS&&!BE", makeAuthData("cloud.myhome.org", flagUserPresent|flagUserVerified|flagBackupState, 0), ErrInvalidAssertion},
		{"BE flipped", makeAuthData("cloud.myhome.org", flagUserPresent|flagUserVerified|flagBackupEligible, 0), ErrInvalidAssertion},
		{"wrong rpIdHash", makeAuthData("other.myhome.org", flagUserPresent|flagUserVerified, 0), ErrInvalidAssertion},
	}
	for i, tc := range badAuthData {
		pid := fmt.Sprintf("plan_badad_%03d", i)
		ch, err := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", pid, planA)
		if err != nil {
			t.Fatalf("BeginStepUpPlan(%s): %v", pid, err)
		}
		cd, _ := json.Marshal(map[string]any{"type": "webauthn.get", "challenge": ch.ChallengeB64, "origin": ch.Origin, "crossOrigin": false})
		a := signEdDSAAssertionRaw(priv, ch.ID, credID, cd, tc.ad)
		if _, err := store.VerifyStepUpPlan(a, testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", pid, planA); !errors.Is(err, tc.want) {
			t.Fatalf("badAuthData %s err = %v, want %v", tc.name, err, tc.want)
		}
	}

	// Valid UV step-up with ED=1 + extension bytes succeeds and returns exact bound PlanID + PlanDigest!
	chOK, _ := store.BeginStepUpPlan(testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_ok_0001", planA)
	cdOK, _ := json.Marshal(map[string]any{
		"type": "webauthn.get", "challenge": chOK.ChallengeB64, "origin": chOK.Origin,
		"crossOrigin": false, "tokenBinding": map[string]string{"status": "supported"},
	})
	adOK := makeAuthData(chOK.RPID, flagUserPresent|flagUserVerified|flagExtensionData, 0, 0xa0)
	res, err := store.VerifyStepUpPlan(signEdDSAAssertionRaw(priv, chOK.ID, credID, cdOK, adOK), testAdminID, "cloud.myhome.org", "https://cloud.myhome.org", "plan_ok_0001", planA)
	if err != nil || res.Kind != CeremonyStepUpPlan || res.PlanID != "plan_ok_0001" || res.PlanDigest != planA || !res.UserVerified {
		t.Fatalf("valid step-up VerifyStepUpPlan = %+v, err=%v", res, err)
	}
}

func TestPasskeyStoreConcurrency(t *testing.T) {
	store := NewStore(nil)
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	credID := base64.RawURLEncoding.EncodeToString([]byte("cred-concurrent"))
	_ = store.Register(Credential{
		ID:        credID,
		AccountID: testMemberID,
		Label:     "Laptop",
		RPID:      "cloud.myhome.org",
		Origin:    "https://cloud.myhome.org",
		Algorithm: AlgEdDSA,
		PublicKey: pub,
	})

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch, err := store.BeginSignIn(testMemberID, "cloud.myhome.org", "https://cloud.myhome.org", false)
			if err != nil {
				t.Errorf("BeginSignIn: %v", err)
				return
			}
			a := signEdDSAAssertion(t, priv, ch, credID, flagUserPresent, 0)
			if _, err := store.VerifySignIn(a, testMemberID, "cloud.myhome.org", "https://cloud.myhome.org"); err != nil {
				t.Errorf("VerifySignIn: %v", err)
			}
			_ = store.Snapshot()
		}()
	}
	wg.Wait()
}
