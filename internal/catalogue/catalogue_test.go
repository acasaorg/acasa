package catalogue

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func mustSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func validImmichManifestJSON() []byte {
	return []byte(`{
		"id": "immich",
		"version": "2.1.0",
		"name": "Immich",
		"description": "Self-hosted photo and video backup.",
		"category": "photos",
		"source": "https://github.com/immich-app/immich",
		"maintainers": ["vladsendrix"],
		"web": {"service": "server", "port": 2283},
		"healthCheck": {"path": "/api/server/ping"},
		"data": ["postgres", "library"],
		"minimumMemoryMB": 2048,
		"gpu": "optional",
		"networkIdentity": false,
		"secrets": [
			{"name": "db_password", "env_var": "DB_PASSWORD", "format": "hex", "bytes": 32},
			{"name": "jwt_secret", "env_var": "JWT_SECRET", "format": "base64url", "bytes": 32},
			{"name": "api_key", "env_var": "API_KEY", "format": "alphanum", "bytes": 16}
		],
		"settings": {
			"type": "object",
			"additionalProperties": false,
			"required": ["timezone"],
			"properties": {
				"timezone": {"type": "string", "env_var": "TZ", "minLength": 2, "maxLength": 64, "pattern": "^[A-Za-z0-9_/+\\-]+$"},
				"upload_threads": {"type": "integer", "env_var": "UPLOAD_THREADS", "default": 4, "minimum": 1, "maximum": 16},
				"enable_ml": {"type": "boolean", "env_var": "ENABLE_ML", "default": true},
				"log_level": {"type": "string", "env_var": "LOG_LEVEL", "default": "info", "enum": ["error", "warn", "info"]}
			}
		}
	}`)
}

func TestVerifyIndexSignatureExpiryRollbackAndBlocklistVariants(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	manifestBytes := validImmichManifestJSON()
	composeBytes := []byte("services:\n  server:\n    image: ghcr.io/immich-app/immich-server:v2.1.0\n")

	idx := Index{
		SchemaVersion: 1,
		Sequence:      42,
		IssuedAt:      now.Add(-1 * time.Hour),
		ExpiresAt:     now.Add(24 * time.Hour),
		Apps: []AppIndexEntry{
			{
				ID: "immich",
				Versions: []ReleaseEntry{
					{
						Version:        "2.1.0",
						ManifestSHA256: mustSHA256(manifestBytes),
						ComposeSHA256:  mustSHA256(composeBytes),
						RolloutStage:   StageCanary,
						ReleasedAt:     now.Add(-2 * time.Hour),
					},
					{
						Version:        "2.0.9+build1",
						ManifestSHA256: mustSHA256(manifestBytes),
						ComposeSHA256:  mustSHA256(composeBytes),
						RolloutStage:   StageFull,
						SecurityFix:    true,
						ReleasedAt:     now.Add(-48 * time.Hour),
					},
				},
			},
		},
		BlockedVersions: map[string][]BlockedVersion{
			"immich": {
				{Version: "2.0.9", Reason: "database migration bug", Advisory: "ACASA-2026-001"},
			},
		},
	}
	payload, err := json.Marshal(idx)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	env, err := SignIndex("cat-2026-q4", payload, priv)
	if err != nil {
		t.Fatalf("SignIndex: %v", err)
	}

	curTime := now
	opts := VerifyOptions{
		TrustedKeys: map[string]ed25519.PublicKey{"cat-2026-q4": pub, "alias-key": pub},
		MinSequence: 40,
		Now:         func() time.Time { return curTime },
	}

	verified, err := VerifyIndex(env, opts)
	if err != nil {
		t.Fatalf("VerifyIndex: %v", err)
	}

	// Tampering KeyID (even to an alias pointing at the same pubkey) MUST fail signature check!
	aliasEnv := env
	aliasEnv.KeyID = "alias-key"
	if _, err := VerifyIndex(aliasEnv, opts); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("swapped KeyID err = %v, want ErrInvalidSignature", err)
	}

	// Uppercase hex signature MUST be rejected.
	upperEnv := env
	upperEnv.Signature = strings.ToUpper(env.Signature)
	if _, err := VerifyIndex(upperEnv, opts); !errors.Is(err, ErrInvalidSignature) {
		t.Fatalf("uppercase signature err = %v, want ErrInvalidSignature", err)
	}

	// SemVer build-metadata variant (2.0.9+build1) MUST be caught by block on 2.0.9!
	if _, _, err := verified.VerifyReleasePayloads("immich", "2.0.9+build1", manifestBytes, composeBytes); !errors.Is(err, ErrVersionBlocked) {
		t.Fatalf("blocked build-metadata variant err = %v, want ErrVersionBlocked", err)
	}
	if _, err := verified.EvaluateRollout("server-random-id-1234", "immich", "2.0.9+build1"); !errors.Is(err, ErrVersionBlocked) {
		t.Fatalf("blocked variant rollout err = %v, want ErrVersionBlocked", err)
	}

	// Valid release passes digest & schema verification.
	manifest, rel, err := verified.VerifyReleasePayloads("immich", "2.1.0", manifestBytes, composeBytes)
	if err != nil {
		t.Fatalf("VerifyReleasePayloads: %v", err)
	}
	if manifest.ID != "immich" || rel.Version != "2.1.0" {
		t.Fatalf("unexpected manifest/release: %+v %+v", manifest, rel)
	}

	// Advancing time past ExpiresAt MUST cause cached VerifiedIndex lookups to fail!
	curTime = now.Add(25 * time.Hour)
	if _, err := verified.LookupRelease("immich", "2.1.0"); !errors.Is(err, ErrExpiredIndex) {
		t.Fatalf("cached expired index LookupRelease err = %v, want ErrExpiredIndex", err)
	}
	curTime = now

	// Validate settings with defaults, JSON number decoding, and strict rejections.
	settingsMap, err := DecodeSettingsJSON([]byte(`{"timezone": "Europe/Bucharest", "upload_threads": 8}`))
	if err != nil {
		t.Fatalf("DecodeSettingsJSON: %v", err)
	}
	envVars, err := ValidateAndResolveSettings(manifest, settingsMap)
	if err != nil {
		t.Fatalf("ValidateAndResolveSettings: %v", err)
	}
	if envVars["TZ"] != "Europe/Bucharest" || envVars["UPLOAD_THREADS"] != "8" || envVars["ENABLE_ML"] != "true" || envVars["LOG_LEVEL"] != "info" {
		t.Fatalf("unexpected resolved env: %+v", envVars)
	}

	// Explicit null MUST be rejected.
	if _, err := ValidateAndResolveSettings(manifest, map[string]any{"timezone": "UTC", "upload_threads": nil}); !errors.Is(err, ErrInvalidSettings) {
		t.Fatalf("null setting err = %v, want ErrInvalidSettings", err)
	}
	// Float64 beyond 2^53 precision limit MUST be rejected.
	if _, err := ValidateAndResolveSettings(manifest, map[string]any{"timezone": "UTC", "upload_threads": float64(1 << 54)}); !errors.Is(err, ErrInvalidSettings) {
		t.Fatalf("imprecise float64 err = %v, want ErrInvalidSettings", err)
	}
	// Control characters and Unicode line separators MUST be rejected.
	for _, badTZ := range []string{"UTC\x1b[31m", "UTC\u2028EVIL=1", "UTC\nEVIL=1"} {
		if _, err := ValidateAndResolveSettings(manifest, map[string]any{"timezone": badTZ}); !errors.Is(err, ErrInvalidSettings) {
			t.Fatalf("bad string %q err = %v, want ErrInvalidSettings", badTZ, err)
		}
	}

	// Server-side secret generation: alphanum for 16 bytes must be >= 22 chars (~131 bits), and JSON marshal refused.
	secrets, err := GenerateSecrets(manifest.Secrets)
	if err != nil {
		t.Fatalf("GenerateSecrets: %v", err)
	}
	vals := secrets.Values()
	if len(vals["DB_PASSWORD"]) != 64 || len(vals["API_KEY"]) < 22 {
		t.Fatalf("unexpected secret lengths: db=%d api_key=%d", len(vals["DB_PASSWORD"]), len(vals["API_KEY"]))
	}
	if _, err := json.Marshal(secrets); err == nil {
		t.Fatalf("expected json.Marshal(GeneratedSecrets) to fail")
	}
	if strings.Contains(secrets.String(), vals["DB_PASSWORD"]) || strings.Contains(fmt.Sprint(secrets.LogValue()), vals["API_KEY"]) {
		t.Fatalf("GeneratedSecrets leaked value")
	}
}

func TestCaseFoldedDuplicateJSONKeysAndSequenceZeroRejected(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	now := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)

	// Case-folded duplicate keys ("sequence" and "SEQUENCE") MUST be rejected!
	dupPayload := fmt.Appendf(nil, `{"schema_version":1,"sequence":10,"SEQUENCE":1,"issued_at":%q,"expires_at":%q,"apps":[]}`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	env, err := SignIndex("k1", dupPayload, priv)
	if err != nil {
		t.Fatalf("SignIndex: %v", err)
	}
	opts := VerifyOptions{
		TrustedKeys: map[string]ed25519.PublicKey{"k1": pub},
		Now:         func() time.Time { return now },
	}
	if _, err := VerifyIndex(env, opts); !errors.Is(err, ErrDuplicateJSONKey) {
		t.Fatalf("case-folded duplicate key err = %v, want ErrDuplicateJSONKey", err)
	}

	// Sequence 0 MUST be rejected even when MinSequence == 0.
	seqZero := fmt.Appendf(nil, `{"schema_version":1,"sequence":0,"issued_at":%q,"expires_at":%q,"apps":[]}`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(time.Hour).Format(time.RFC3339))
	env0, _ := SignIndex("k1", seqZero, priv)
	if _, err := VerifyIndex(env0, opts); !errors.Is(err, ErrIndexRollback) {
		t.Fatalf("sequence 0 err = %v, want ErrIndexRollback", err)
	}

	// Excessive validity window (> 14 days) MUST be rejected.
	longValid := fmt.Appendf(nil, `{"schema_version":1,"sequence":1,"issued_at":%q,"expires_at":%q,"apps":[]}`,
		now.Add(-time.Hour).Format(time.RFC3339), now.Add(365*24*time.Hour).Format(time.RFC3339))
	envLong, _ := SignIndex("k1", longValid, priv)
	if _, err := VerifyIndex(envLong, opts); !errors.Is(err, ErrExpiredIndex) {
		t.Fatalf("365-day validity window err = %v, want ErrExpiredIndex", err)
	}
}

func TestReservedEnvVarsServiceScopedExceptionsAndBadDefaultsRejected(t *testing.T) {
	m := AppManifest{
		ID:              "adguard-home",
		Version:         "0.107.55",
		Name:            "AdGuard Home",
		Description:     "Network-wide DNS blocker.",
		Category:        "network",
		Source:          "https://github.com/AdguardTeam/AdGuardHome",
		Maintainers:     []string{"vladsendrix"},
		Web:             WebEndpoint{Service: "adguard", Port: 3000},
		HealthCheck:     HealthCheckSpec{Path: "/"},
		Data:            []string{"conf", "work"},
		MinimumMemoryMB: 256,
		GPU:             "none",
		Ports: []ExtraPort{
			{Service: "adguard", Port: 53, Protocol: "udp", Purpose: "DNS"},
			{Service: "adguard", Port: 53, Protocol: "tcp", Purpose: "DNS"},
		},
		Exceptions: []ExceptionSpec{
			{Service: "adguard", Kind: "host-network", Reason: "Needs port 53 on the LAN"},
		},
	}
	if err := ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest: %v", err)
	}
	if !m.HasNonGatewayPorts() || !m.HasSecurityExceptions() {
		t.Fatalf("expected non-gateway ports and security exceptions")
	}
	if svcs := m.ExceptionServices("host-network"); len(svcs) != 1 || svcs[0] != "adguard" {
		t.Fatalf("ExceptionServices(host-network) = %v, want [adguard]", svcs)
	}

	// Reserved env_var APP_DATA MUST be rejected in settings.
	badEnv := m
	badEnv.Settings = &SettingsSchema{
		Type: "object",
		Properties: map[string]SettingProperty{
			"dir": {Type: "string", EnvVar: "APP_DATA"},
		},
	}
	if err := ValidateManifest(badEnv); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("APP_DATA env_var err = %v, want ErrInvalidManifest", err)
	}

	// Invalid default value MUST be caught at ValidateManifest time.
	badDef := m
	badDef.Settings = &SettingsSchema{
		Type: "object",
		Properties: map[string]SettingProperty{
			"tz": {Type: "string", EnvVar: "TZ", Default: "UTC\nEVIL=1"},
		},
	}
	if err := ValidateManifest(badDef); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("bad default err = %v, want ErrInvalidManifest", err)
	}

	// Nested counted regex quantifiers MUST be rejected.
	badRe := m
	badRe.Settings = &SettingsSchema{
		Type: "object",
		Properties: map[string]SettingProperty{
			"s": {Type: "string", EnvVar: "S_VAL", Pattern: "(a{20}){20}"},
		},
	}
	if err := ValidateManifest(badRe); !errors.Is(err, ErrInvalidManifest) {
		t.Fatalf("nested regex err = %v, want ErrInvalidManifest", err)
	}
}

func TestDeterministicRolloutDistributionAndSecurityBypass(t *testing.T) {
	canaryCount := 0
	earlyCount := 0
	const sampleSize = 2000

	canaryRel := ReleaseEntry{Version: "3.0.0", RolloutStage: StageCanary}
	earlyRel := ReleaseEntry{Version: "3.0.0", RolloutStage: StageEarly}
	secRel := ReleaseEntry{Version: "3.0.1", RolloutStage: StageCanary, SecurityFix: true}

	// Invalid server ID with newline MUST be rejected.
	if _, err := evaluateReleaseRollout("server\ninjected", "immich", canaryRel); !errors.Is(err, ErrInvalidRollout) {
		t.Fatalf("newline in serverID err = %v, want ErrInvalidRollout", err)
	}

	for i := range sampleSize {
		sid := fmt.Sprintf("acasa-server-%06d", i)
		d1, err := evaluateReleaseRollout(sid, "immich", canaryRel)
		if err != nil {
			t.Fatalf("evaluateReleaseRollout(canary): %v", err)
		}
		if d1.Eligible {
			canaryCount++
		}
		d2, err := evaluateReleaseRollout(sid, "immich", earlyRel)
		if err != nil {
			t.Fatalf("evaluateReleaseRollout(early): %v", err)
		}
		if d1.Eligible && !d2.Eligible {
			t.Fatalf("canary server %s excluded from early wave", sid)
		}
		if d2.Eligible {
			earlyCount++
		}
		dSec, err := evaluateReleaseRollout(sid, "immich", secRel)
		if err != nil {
			t.Fatalf("evaluateReleaseRollout(security): %v", err)
		}
		if !dSec.Eligible || !dSec.BypassedSecurity {
			t.Fatalf("security fix did not bypass rollout: %+v", dSec)
		}
	}
	if canaryCount < 55 || canaryCount > 155 {
		t.Fatalf("canary count = %d/%d, expected ~5%% (100)", canaryCount, sampleSize)
	}
	if earlyCount < 500 || earlyCount > 700 {
		t.Fatalf("early count = %d/%d, expected ~30%% (600)", earlyCount, sampleSize)
	}
}

func TestNewestIsForEverybodyAndNotBlocked(t *testing.T) {
	now := time.Now()
	full := func(version string) ReleaseEntry { return ReleaseEntry{Version: version, RolloutStage: StageFull} }
	v := &VerifiedIndex{
		expiresAt: now.Add(time.Hour), nowFn: func() time.Time { return now },
		apps: map[string]map[string]ReleaseEntry{
			"some-app": {"1.9.0": full("1.9.0"), "1.10.0": full("1.10.0"), "2.0.0": full("2.0.0"), "3.0.0": {Version: "3.0.0", RolloutStage: "canary"}},
			"bad-app":  {"1.0.0": full("1.0.0")},
		},
		canonApps: map[string]map[string]string{
			"some-app": {"1.9.0": "1.9.0", "1.10.0": "1.10.0", "2.0.0": "2.0.0", "3.0.0": "3.0.0"}, "bad-app": {"1.0.0": "1.0.0"},
		},
		blocked: map[string]map[string]BlockedVersion{"some-app": {"2.0.0": {Version: "2.0.0"}}, "bad-app": {"1.0.0": {Version: "1.0.0"}}},
	}
	if got := v.AllNewest(); len(got) != 1 || got["some-app"] != "1.10.0" {
		t.Errorf("got %v", got)
	}
	now = now.Add(2 * time.Hour)
	if got := v.AllNewest(); len(got) != 0 {
		t.Errorf("an old list still offers %v", got)
	}
}
