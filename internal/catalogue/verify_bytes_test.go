package catalogue_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
)

func sampleUptimeKumaPayloads(t *testing.T) ([]byte, []byte) {
	t.Helper()
	manifest := catalogue.AppManifest{
		ID:              "uptime-kuma",
		Name:            "Uptime Kuma",
		Description:     "Watches your websites and services.",
		Category:        "monitoring",
		Version:         "2.5.13",
		Source:          "https://github.com/louislam/uptime-kuma",
		Maintainers:     []string{"acasa-test"},
		Web:             catalogue.WebEndpoint{Service: "uptime-kuma", Port: 3001},
		HealthCheck:     catalogue.HealthCheckSpec{Path: "/api/entry-page"},
		Data:            []string{"data"},
		MinimumMemoryMB: 256,
		GPU:             "none",
	}
	mRaw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	cRaw := []byte("services:\n  uptime-kuma:\n    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e\n    volumes:\n      - ${APP_DATA}/data:/app/data\n")
	return mRaw, cRaw
}

func TestVerifyIndexBytesAndStoredRelease(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	mRaw, cRaw := sampleUptimeKumaPayloads(t)
	envRaw, err := testsign.SignRelease(5, "uptime-kuma", "2.5.13", mRaw, cRaw, now)
	if err != nil {
		t.Fatal(err)
	}

	idx, err := catalogue.VerifyIndexBytes(envRaw, catalogue.VerifyOptions{
		TrustedKeys: testsign.TrustedKeys(),
		MinSequence: 5,
		Now:         func() time.Time { return now.Add(time.Hour) },
	})
	if err != nil {
		t.Fatalf("VerifyIndexBytes: %v", err)
	}
	if idx.Sequence() != 5 {
		t.Fatalf("got sequence %d, want 5", idx.Sequence())
	}

	// VerifyIndexBytes rejects expired catalogues, while VerifyStoredRelease
	// allows offline restart of an already-installed version.
	if _, err := catalogue.VerifyIndexBytes(envRaw, catalogue.VerifyOptions{
		TrustedKeys: testsign.TrustedKeys(),
		MinSequence: 5,
		Now:         func() time.Time { return now.Add(30 * 24 * time.Hour) },
	}); !errors.Is(err, catalogue.ErrExpiredIndex) {
		t.Fatalf("expected ErrExpiredIndex, got %v", err)
	}

	manifest, rel, err := catalogue.VerifyStoredRelease(envRaw, mRaw, cRaw, testsign.TrustedKeys(), "uptime-kuma", "2.5.13")
	if err != nil {
		t.Fatalf("VerifyStoredRelease: %v", err)
	}
	if manifest.ID != "uptime-kuma" || rel.Version != "2.5.13" {
		t.Fatalf("unexpected result: %s@%s", manifest.ID, rel.Version)
	}

	// Tampered compose must fail digest verification.
	if _, _, err := catalogue.VerifyStoredRelease(envRaw, mRaw, append(cRaw, '\n'), testsign.TrustedKeys(), "uptime-kuma", "2.5.13"); !errors.Is(err, catalogue.ErrDigestMismatch) {
		t.Fatalf("expected ErrDigestMismatch, got %v", err)
	}

	// Bad signature must fail before payload parsing (even with invalid payload JSON).
	badEnv, _ := json.Marshal(catalogue.SignedEnvelope{
		KeyID:     testsign.KeyID,
		Payload:   []byte("not-json"),
		Signature: "00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
	})
	if _, _, err := catalogue.VerifyStoredRelease(badEnv, mRaw, cRaw, testsign.TrustedKeys(), "uptime-kuma", "2.5.13"); !errors.Is(err, catalogue.ErrInvalidSignature) {
		t.Fatalf("expected ErrInvalidSignature, got %v", err)
	}
}
