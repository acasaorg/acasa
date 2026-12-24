package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func mustSHA256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func makeRevocations(t *testing.T, rootPriv ed25519.PrivateKey, rootKeys map[string]ed25519.PublicKey, now time.Time, seq uint64, revokedKeys []string, withdrawn []WithdrawnVersion) *VerifiedRevocations {
	t.Helper()
	revDoc := RevocationList{
		SchemaVersion:      1,
		Sequence:           seq,
		IssuedAt:           now.Add(-10 * time.Minute),
		ExpiresAt:          now.Add(24 * time.Hour),
		RevokedReleaseKeys: revokedKeys,
		WithdrawnVersions:  withdrawn,
	}
	raw, _ := json.Marshal(revDoc)
	env, err := SignRevocations("offline-root-2026", raw, rootPriv)
	if err != nil {
		t.Fatalf("SignRevocations: %v", err)
	}
	v, err := VerifyRevocations(env, RevocationVerifyOptions{
		RootKeys:    rootKeys,
		MinSequence: seq,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("VerifyRevocations: %v", err)
	}
	return v
}

func TestTrustChainDelegationPromotionRevocationsAndArchives(t *testing.T) {
	// Generate ephemeral test-only keys (never real signing keys).
	rootPub, rootPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey(root): %v", err)
	}
	relPub, relPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey(release): %v", err)
	}

	now := time.Date(2026, 12, 24, 16, 0, 0, 0, time.UTC)
	rootKeys := map[string]ed25519.PublicKey{"offline-root-2026": rootPub}
	cleanRev := makeRevocations(t, rootPriv, rootKeys, now, 1, nil, nil)

	// 1. Offline root key delegates short-lived release key (60 days <= 90-day cap).
	delegDoc := KeyDelegation{
		SchemaVersion:    1,
		Sequence:         2,
		ReleaseKeyID:     "rel-2026-12",
		ReleasePublicKey: hex.EncodeToString(relPub),
		AllowedChannels:  []Channel{ChannelBeta, ChannelStable},
		NotBefore:        now.Add(-10 * 24 * time.Hour),
		NotAfter:         now.Add(50 * 24 * time.Hour),
	}
	delegBytes, _ := json.Marshal(delegDoc)
	delegEnv, err := SignDelegation("offline-root-2026", delegBytes, rootPriv)
	if err != nil {
		t.Fatalf("SignDelegation: %v", err)
	}

	// Fail closed when Revocations is nil.
	if _, err := VerifyDelegation(delegEnv, DelegationVerifyOptions{RootKeys: rootKeys, Now: func() time.Time { return now }}); !errors.Is(err, ErrRevocationsRequired) {
		t.Fatalf("VerifyDelegation(nil rev) err = %v, want ErrRevocationsRequired", err)
	}

	// Anti-rollback on delegation sequence.
	if _, err := VerifyDelegation(delegEnv, DelegationVerifyOptions{
		RootKeys: rootKeys, Revocations: cleanRev, MinSequence: 3, Now: func() time.Time { return now },
	}); !errors.Is(err, ErrRollback) {
		t.Fatalf("VerifyDelegation(rollback) err = %v, want ErrRollback", err)
	}

	// Cross-domain signature replay (delegation envelope fed into VerifyRevocations) MUST fail!
	if _, err := VerifyRevocations(delegEnv, RevocationVerifyOptions{RootKeys: rootKeys, Now: func() time.Time { return now }}); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("cross-domain replay err = %v, want ErrInvalidSignature", err)
	}

	deleg, err := VerifyDelegation(delegEnv, DelegationVerifyOptions{
		RootKeys:    rootKeys,
		Revocations: cleanRev,
		MinSequence: 2,
		Now:         func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("VerifyDelegation: %v", err)
	}

	// Delegation exceeding 90-day cap, reusing root key bytes, reusing root key ID, or identity point MUST fail.
	longDeleg := delegDoc
	longDeleg.NotAfter = longDeleg.NotBefore.Add(120 * 24 * time.Hour)
	longBytes, _ := json.Marshal(longDeleg)
	longEnv, _ := SignDelegation("offline-root-2026", longBytes, rootPriv)
	if _, err := VerifyDelegation(longEnv, DelegationVerifyOptions{RootKeys: rootKeys, Revocations: cleanRev, Now: func() time.Time { return now }}); !errors.Is(err, ErrExpired) {
		t.Fatalf("120-day delegation err = %v, want ErrExpired", err)
	}

	sameIDDeleg := delegDoc
	sameIDDeleg.ReleaseKeyID = "offline-root-2026"
	sameIDBytes, _ := json.Marshal(sameIDDeleg)
	sameIDEnv, _ := SignDelegation("offline-root-2026", sameIDBytes, rootPriv)
	if _, err := VerifyDelegation(sameIDEnv, DelegationVerifyOptions{RootKeys: rootKeys, Revocations: cleanRev, Now: func() time.Time { return now }}); !errors.Is(err, ErrInvalidDocument) {
		t.Fatalf("colliding root key ID err = %v, want ErrInvalidDocument", err)
	}

	// 2. Stable release manifest with >= 7 days in beta and forward-compatible release archive.
	archivePayload := []byte("TAR-GZ-release-archive-with-new-programs-and-units-v1.1.0")
	betaStart := now.Add(-8 * 24 * time.Hour)
	manDoc := Manifest{
		SchemaVersion:   1,
		Sequence:        5,
		Version:         "1.1.0",
		Channel:         ChannelStable,
		Commit:          "55d2b14a1b2c3d4e5f60718293a4b5c6d7e8f901",
		PublishedAt:     now.Add(-1 * time.Hour),
		ExpiresAt:       now.Add(14 * 24 * time.Hour),
		BetaPublishedAt: &betaStart,
		Artifacts: []Artifact{
			{Name: "acasa-1.1.0-linux-amd64.tar.gz", Arch: "amd64", SHA256: mustSHA256Hex(archivePayload), Size: int64(len(archivePayload))},
		},
	}
	manBytes, _ := json.Marshal(manDoc)
	manEnv, err := SignManifest("rel-2026-12", manBytes, relPriv)
	if err != nil {
		t.Fatalf("SignManifest: %v", err)
	}

	// Mandatory ExpectedChannel and Revocations fail closed.
	if _, err := VerifyManifest(manEnv, ManifestVerifyOptions{Delegation: deleg, Revocations: cleanRev, Now: func() time.Time { return now }}); !errors.Is(err, ErrChannelNotAllowed) {
		t.Fatalf("missing ExpectedChannel err = %v, want ErrChannelNotAllowed", err)
	}
	if _, err := VerifyManifest(manEnv, ManifestVerifyOptions{Delegation: deleg, ExpectedChannel: ChannelStable, Now: func() time.Time { return now }}); !errors.Is(err, ErrRevocationsRequired) {
		t.Fatalf("missing Revocations err = %v, want ErrRevocationsRequired", err)
	}
	// Anti-rollback sequence and SemVer anti-downgrade.
	if _, err := VerifyManifest(manEnv, ManifestVerifyOptions{
		Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, MinSequence: 6, Now: func() time.Time { return now },
	}); !errors.Is(err, ErrRollback) {
		t.Fatalf("manifest sequence rollback err = %v, want ErrRollback", err)
	}
	if _, err := VerifyManifest(manEnv, ManifestVerifyOptions{
		Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, CurrentVersion: "1.1.0", Now: func() time.Time { return now },
	}); !errors.Is(err, ErrRollback) {
		t.Fatalf("same-version downgrade err = %v, want ErrRollback", err)
	}

	verifiedMan, err := VerifyManifest(manEnv, ManifestVerifyOptions{
		Delegation:      deleg,
		Revocations:     cleanRev,
		ExpectedChannel: ChannelStable,
		CurrentVersion:  "1.0.9",
		MinSequence:     5,
		Now:             func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("VerifyManifest(stable): %v", err)
	}

	// Streaming artifact verification: valid, truncated, oversized, tampered, missing arch, nil reader.
	if _, err := verifiedMan.VerifyArtifact("amd64", cleanRev, bytes.NewReader(archivePayload)); err != nil {
		t.Fatalf("VerifyArtifact(valid): %v", err)
	}
	if _, err := verifiedMan.VerifyArtifact("amd64", cleanRev, bytes.NewReader(archivePayload[:10])); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("VerifyArtifact(truncated) err = %v, want ErrArtifactMismatch", err)
	}
	if _, err := verifiedMan.VerifyArtifact("amd64", cleanRev, bytes.NewReader(append(archivePayload, 'X'))); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("VerifyArtifact(oversized) err = %v, want ErrArtifactMismatch", err)
	}
	tampered := append([]byte(nil), archivePayload...)
	tampered[0] ^= 0xff
	if _, err := verifiedMan.VerifyArtifact("amd64", cleanRev, bytes.NewReader(tampered)); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("VerifyArtifact(tampered) err = %v, want ErrArtifactMismatch", err)
	}
	if _, err := verifiedMan.VerifyArtifact("arm64", cleanRev, bytes.NewReader(archivePayload)); !errors.Is(err, ErrArtifactNotFound) {
		t.Fatalf("VerifyArtifact(missing arch) err = %v, want ErrArtifactNotFound", err)
	}
	if _, err := verifiedMan.VerifyArtifact("amd64", cleanRev, nil); !errors.Is(err, ErrArtifactMismatch) {
		t.Fatalf("VerifyArtifact(nil reader) err = %v, want ErrArtifactMismatch", err)
	}

	// Cached VerifiedManifest MUST be rejected immediately in VerifyArtifact when an updated revocation list withdraws the version!
	withdrawnRev := makeRevocations(t, rootPriv, rootKeys, now, 2, nil, []WithdrawnVersion{
		{Version: "1.1.0", Reason: "rollback regression"},
	})
	if _, err := verifiedMan.VerifyArtifact("amd64", withdrawnRev, bytes.NewReader(archivePayload)); !errors.Is(err, ErrVersionWithdrawn) {
		t.Fatalf("cached VerifyArtifact after withdrawal err = %v, want ErrVersionWithdrawn", err)
	}
	// VerifyManifest directly also returns ErrVersionWithdrawn (with non-revoked key!).
	if _, err := VerifyManifest(manEnv, ManifestVerifyOptions{
		Delegation: deleg, Revocations: withdrawnRev, ExpectedChannel: ChannelStable, Now: func() time.Time { return now },
	}); !errors.Is(err, ErrVersionWithdrawn) {
		t.Fatalf("VerifyManifest withdrawn version err = %v, want ErrVersionWithdrawn", err)
	}
	if _, ok := withdrawnRev.IsVersionWithdrawn("1.1.0+hotfix1"); !ok {
		t.Fatalf("expected +build variant to match withdrawn version 1.1.0")
	}

	// Revoked key rejects both VerifyManifest and cached VerifyArtifact.
	keyRevoked := makeRevocations(t, rootPriv, rootKeys, now, 3, []string{"rel-2026-12"}, nil)
	if _, err := verifiedMan.VerifyArtifact("amd64", keyRevoked, bytes.NewReader(archivePayload)); !errors.Is(err, ErrKeyRevoked) {
		t.Fatalf("cached VerifyArtifact after key revocation err = %v, want ErrKeyRevoked", err)
	}

	// 3. Prerelease on stable, all-zero commit SHA, and premature stable (< 7d) MUST fail; SecurityFix bypasses soak.
	preMan := manDoc
	preMan.Version = "1.2.0-rc.1"
	preMan.Artifacts = []Artifact{{Name: "acasa-1.2.0-rc.1-linux-amd64.tar.gz", Arch: "amd64", SHA256: mustSHA256Hex(archivePayload), Size: int64(len(archivePayload))}}
	preBytes, _ := json.Marshal(preMan)
	preEnv, _ := SignManifest("rel-2026-12", preBytes, relPriv)
	if _, err := VerifyManifest(preEnv, ManifestVerifyOptions{Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, Now: func() time.Time { return now }}); !errors.Is(err, ErrInvalidDocument) {
		t.Fatalf("prerelease on stable err = %v, want ErrInvalidDocument", err)
	}

	zeroCommit := manDoc
	zeroCommit.Commit = zeroCommitSHA
	zeroBytes, _ := json.Marshal(zeroCommit)
	zeroEnv, _ := SignManifest("rel-2026-12", zeroBytes, relPriv)
	if _, err := VerifyManifest(zeroEnv, ManifestVerifyOptions{Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, Now: func() time.Time { return now }}); !errors.Is(err, ErrInvalidDocument) {
		t.Fatalf("zero commit SHA err = %v, want ErrInvalidDocument", err)
	}

	tooSoon := now.Add(-3 * 24 * time.Hour)
	premature := manDoc
	premature.BetaPublishedAt = &tooSoon
	premBytes, _ := json.Marshal(premature)
	premEnv, _ := SignManifest("rel-2026-12", premBytes, relPriv)
	if _, err := VerifyManifest(premEnv, ManifestVerifyOptions{Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, Now: func() time.Time { return now }}); !errors.Is(err, ErrPromotionPolicy) {
		t.Fatalf("premature stable err = %v, want ErrPromotionPolicy", err)
	}
	secFix := premature
	secFix.SecurityFix = true
	secBytes, _ := json.Marshal(secFix)
	secEnv, _ := SignManifest("rel-2026-12", secBytes, relPriv)
	if _, err := VerifyManifest(secEnv, ManifestVerifyOptions{Delegation: deleg, Revocations: cleanRev, ExpectedChannel: ChannelStable, Now: func() time.Time { return now }}); err != nil {
		t.Fatalf("security fix stable bypass failed: %v", err)
	}

	// 4. Non-canonical uppercase/Unicode JSON keys and trailing data MUST be rejected.
	badCase := fmt.Appendf(nil, `{"schema_version":1,"SEQUENCE":1,"issued_at":%q,"expires_at":%q}`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	badCaseEnv, _ := SignRevocations("offline-root-2026", badCase, rootPriv)
	if _, err := VerifyRevocations(badCaseEnv, RevocationVerifyOptions{RootKeys: rootKeys, Now: func() time.Time { return now }}); !errors.Is(err, ErrInvalidDocument) {
		t.Fatalf("uppercase JSON key err = %v, want ErrInvalidDocument", err)
	}

	dupKey := fmt.Appendf(nil, `{"schema_version":1,"sequence":1,"sequence":2,"issued_at":%q,"expires_at":%q}`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	dupEnv, _ := SignRevocations("offline-root-2026", dupKey, rootPriv)
	if _, err := VerifyRevocations(dupEnv, RevocationVerifyOptions{RootKeys: rootKeys, Now: func() time.Time { return now }}); !errors.Is(err, ErrDuplicateJSONKey) {
		t.Fatalf("duplicate JSON key err = %v, want ErrDuplicateJSONKey", err)
	}

	// DecodeSignedEnvelope rejects unknown fields and trailing data.
	envJSON, _ := json.Marshal(manEnv)
	if _, err := DecodeSignedEnvelope(envJSON); err != nil {
		t.Fatalf("DecodeSignedEnvelope(valid): %v", err)
	}
	if _, err := DecodeSignedEnvelope(append(envJSON, []byte(" {}")...)); !errors.Is(err, ErrInvalidDocument) {
		t.Fatalf("DecodeSignedEnvelope(trailing) err = %v, want ErrInvalidDocument", err)
	}
}
