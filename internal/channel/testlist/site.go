package testlist

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"

	"github.com/acasaorg/acasa/internal/channel"
)

// Archive measures a file.
func Archive(path string) (channel.Archive, error) {
	f, err := os.Open(path) //nolint:gosec // a tool for developers
	if err != nil {
		return channel.Archive{}, err
	}
	defer func() { _ = f.Close() }()
	sum := sha256.New()
	size, err := io.Copy(sum, f)
	return channel.Archive{Size: size, SHA256: hex.EncodeToString(sum.Sum(nil))}, err
}

// Publish writes a release.json where a website has it.
func Publish(folder, name string, file []byte) error {
	if err := os.MkdirAll(filepath.Join(folder, name), 0o750); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(folder, name, "release.json"), file, 0o600)
}
