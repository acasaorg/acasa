package provider_test

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acasaorg/acasa/providers/wireguard/provider"
)

func TestTheProviderNeverPrintsItsKey(t *testing.T) {
	dir := t.TempDir()
	p, err := provider.New(provider.Config{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile(filepath.Join(dir, "server.key")) //nolint:gosec // a test folder
	if err != nil {
		t.Fatal(err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(text)))
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%x", "%d", "%s"} {
		printed := fmt.Sprintf(verb, p)
		for _, form := range []string{fmt.Sprintf("%d %d %d", key[0], key[1], key[2]), fmt.Sprintf("%x", key), fmt.Sprintf("%#x, %#x, %#x", key[0], key[1], key[2])} {
			if strings.Contains(printed, form) {
				t.Errorf("%s shows the key of the server", verb)
			}
		}
	}
}
