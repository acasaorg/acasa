package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/acasaorg/acasa/internal/catalogue"
	"github.com/acasaorg/acasa/internal/catalogue/testsign"
)

func TestTheListOfAppsCanBeTrusted(t *testing.T) {
	folder := t.TempDir()
	if err := signApps(folder, 1, ""); err != nil {
		t.Fatal(err)
	}
	read := func(name string) []byte {
		t.Helper()
		file, err := os.ReadFile(filepath.Join(folder, "apps", name))
		if err != nil {
			t.Fatal(err)
		}
		return file
	}
	index, err := catalogue.VerifyIndexBytes(read("index.json"), catalogue.VerifyOptions{TrustedKeys: testsign.TrustedKeys()})
	if err != nil {
		t.Fatal(err)
	}
	offered := index.AllNewest()
	if len(offered) != 2 {
		t.Errorf("got %v", offered)
	}
	for id, version := range offered {
		to := id + "/" + version + "/"
		if _, _, err := index.VerifyReleasePayloads(id, version, read(to+"manifest.json"), read(to+"compose.yaml")); err != nil {
			t.Errorf("%s: %v", id, err)
		}
	}
}
