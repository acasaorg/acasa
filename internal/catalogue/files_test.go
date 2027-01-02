package catalogue_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testlist"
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

func TestTheFilesOfAVersion(t *testing.T) {
	t.Parallel()
	mRaw, cRaw := sampleUptimeKumaPayloads(t)
	text := testlist.OneApp(5, "uptime-kuma", "2.5.13", mRaw, cRaw, time.Now())
	if _, err := catalogue.ReadIndex(text, 6); !errors.Is(err, catalogue.ErrIndexRollback) {
		t.Errorf("an older list: %v", err)
	}
	idx, err := catalogue.ReadIndex(text, 5)
	if err != nil || idx.Sequence() != 5 {
		t.Fatal(idx, err)
	}
	rel, ok := idx.Entry("uptime-kuma", "2.5.13")
	if _, err := rel.Check("uptime-kuma", mRaw, cRaw); !ok || err != nil {
		t.Errorf("the files of a version: %v, %v", ok, err)
	}
	if _, err := rel.Check("uptime-kuma", mRaw, append(cRaw, '\n')); !errors.Is(err, catalogue.ErrDigestMismatch) {
		t.Errorf("another Compose file: %v", err)
	}
	if _, err := rel.Check("photos", mRaw, cRaw); !errors.Is(err, catalogue.ErrInvalidManifest) {
		t.Errorf("another app: %v", err)
	}
	if _, ok := idx.Entry("uptime-kuma", "9.9.9"); ok {
		t.Error("an unknown version is in the list")
	}
}
