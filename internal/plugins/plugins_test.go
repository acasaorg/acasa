package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestVerificationBinaryDigestSignaturesAndHardenedUnit(t *testing.T) {
	t.Parallel()

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	pluginDir := t.TempDir()
	if err := os.Chmod(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	binDir := filepath.Join(pluginDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	binBytes := []byte("#!/bin/sh\necho plugin\n")
	binPath := filepath.Join(binDir, "tailscale-plugin")
	if err := os.WriteFile(binPath, binBytes, 0o755); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	binSum := sha256.Sum256(binBytes)
	binHex := hex.EncodeToString(binSum[:])

	outsideBin := filepath.Join(outside, "evil")
	if err := os.WriteFile(outsideBin, binBytes, 0o755); err != nil { //nolint:gosec // test executable
		t.Fatal(err)
	}
	if err := os.Symlink(outsideBin, filepath.Join(pluginDir, "escape-bin")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binDir, filepath.Join(pluginDir, "link-dir")); err != nil {
		t.Fatal(err)
	}
	worldWritable := filepath.Join(binDir, "writable-plugin")
	if err := os.WriteFile(worldWritable, binBytes, 0o777); err != nil { //nolint:gosec // intentional test fixture
		t.Fatal(err)
	}
	if err := os.Chmod(worldWritable, 0o777); err != nil { //nolint:gosec // intentional test fixture
		t.Fatal(err)
	}
	setuidBin := filepath.Join(binDir, "setuid-plugin")
	if err := os.WriteFile(setuidBin, binBytes, 0o755); err != nil { //nolint:gosec // intentional test fixture
		t.Fatal(err)
	}
	if err := os.Chmod(setuidBin, os.ModeSetuid|0o755); err != nil { //nolint:gosec // intentional test fixture
		t.Fatal(err)
	}

	makeManifest := func(binary, digest string, requiresRoot bool, extra string) []byte {
		return fmt.Appendf(nil, `{
			"id": "tailscale",
			"name": "Tailscale",
			"version": "1.0.0",
			"kind": "remote_access",
			"binary": %q,
			"binary_sha256": %q,
			"requires_root": %t,
			"settings_schema": {"type": "object", "properties": {"auth_key": {"type": "string"}}},
			"status_cards": [{"id": "conn", "title_key": "plugin.tailscale.status", "fields": ["state"]}]%s
		}`, binary, digest, requiresRoot, extra)
	}

	validJSON := makeManifest("bin/tailscale-plugin", binHex, false, "")
	sig := SignManifest(priv, validJSON)

	// 1. Valid signed catalogue plugin passes and binds verified BinaryAbsPath.
	vm, err := ParseAndVerifyManifest(validJSON, pluginDir, sig, VerifyOptions{TrustedKeys: []ed25519.PublicKey{pub}})
	if err != nil {
		t.Fatalf("valid signed manifest failed: %v", err)
	}
	if !vm.Signed || vm.RequiresStepUp || !vm.FullControlWarning || vm.BinaryAbsPath != binPath {
		t.Errorf("unexpected VerifiedManifest: %+v", vm)
	}

	// 2. Signed manifest with WRONG binary_sha256 MUST fail with ErrBinaryDigest!
	wrongDigestJSON := makeManifest("bin/tailscale-plugin", strings.Repeat("0", 64), false, "")
	wrongDigestSig := SignManifest(priv, wrongDigestJSON)
	if _, err := ParseAndVerifyManifest(wrongDigestJSON, pluginDir, wrongDigestSig, VerifyOptions{TrustedKeys: []ed25519.PublicKey{pub}}); !errors.Is(err, ErrBinaryDigest) {
		t.Fatalf("binary digest mismatch err = %v, want ErrBinaryDigest", err)
	}

	// 3. Unsigned plugin refused unless AllowUnsigned is explicitly true; when allowed sets RequiresStepUp=true.
	if _, err := ParseAndVerifyManifest(validJSON, pluginDir, nil, VerifyOptions{TrustedKeys: []ed25519.PublicKey{pub}}); !errors.Is(err, ErrUnsignedRefused) {
		t.Fatalf("unsigned without opt-in err = %v, want ErrUnsignedRefused", err)
	}
	unsignedVM, err := ParseAndVerifyManifest(validJSON, pluginDir, nil, VerifyOptions{AllowUnsigned: true})
	if err != nil || unsignedVM.Signed || !unsignedVM.RequiresStepUp {
		t.Fatalf("unsigned with opt-in = %+v, %v", unsignedVM, err)
	}

	// 4. Tampered signature -> ErrBadSignature.
	badSig := append([]byte(nil), sig...)
	badSig[0] ^= 0xff
	if _, err := ParseAndVerifyManifest(validJSON, pluginDir, badSig, VerifyOptions{TrustedKeys: []ed25519.PublicKey{pub}}); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("bad signature err = %v, want ErrBadSignature", err)
	}

	// 5. Reject JS bundle unknown field, duplicate JSON key, $ref in schema, bad semver, unsupported kind.
	for name, raw := range map[string][]byte{
		"js-bundle":  makeManifest("bin/tailscale-plugin", binHex, false, `,"js_bundle":"app.js"`),
		"dup-key":    []byte(`{"id":"a","id":"b","name":"A","version":"1.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`),
		"schema-ref": []byte(`{"id":"ts","name":"TS","version":"1.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `","settings_schema":{"type":"object","$ref":"https://evil.example/s"}}`),
		"bad-semver": []byte(`{"id":"ts","name":"TS","version":"01.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`),
	} {
		if _, err := ParseAndVerifyManifest(raw, pluginDir, nil, VerifyOptions{AllowUnsigned: true}); !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("%s err = %v, want ErrInvalidManifest", name, err)
		}
	}
	badKind := []byte(`{"id":"foo","name":"Foo","version":"1.0.0","kind":"storage_driver","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`)
	if _, err := ParseAndVerifyManifest(badKind, pluginDir, nil, VerifyOptions{AllowUnsigned: true}); !errors.Is(err, ErrUnsupportedKind) {
		t.Fatalf("unsupported kind err = %v, want ErrUnsupportedKind", err)
	}

	// 6. Binary security: symlink escape, intermediate symlink dir, world-writable, setuid all refused!
	for name, binRel := range map[string]string{
		"escape-symlink":   "escape-bin",
		"intermed-symlink": "link-dir/tailscale-plugin",
		"world-writable":   "bin/writable-plugin",
		"setuid":           "bin/setuid-plugin",
	} {
		raw := makeManifest(binRel, binHex, false, "")
		if _, err := ParseAndVerifyManifest(raw, pluginDir, nil, VerifyOptions{AllowUnsigned: true}); !errors.Is(err, ErrUnsafeBinary) {
			t.Errorf("%s err = %v, want ErrUnsafeBinary", name, err)
		}
	}

	// 7. Systemd unit rendering: non-root uses DynamicUser + NoNewPrivileges + isolated StateDirectory; root uses User=root; $ expansion rejected.
	unit, err := RenderPluginUnit(vm)
	if err != nil {
		t.Fatalf("RenderPluginUnit: %v", err)
	}
	for _, want := range []string{
		"DynamicUser=yes",
		"NoNewPrivileges=yes",
		"ProtectSystem=strict",
		"StateDirectory=acasa/plugin-state/tailscale",
		"StateDirectoryMode=0700",
		"RuntimeDirectory=acasa/plugins/tailscale",
		"Wants=network-online.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("non-root unit missing %q:\n%s", want, unit)
		}
	}

	rootManifest := makeManifest("bin/tailscale-plugin", binHex, true, "")
	rootVM, err := ParseAndVerifyManifest(rootManifest, pluginDir, nil, VerifyOptions{AllowUnsigned: true})
	if err != nil {
		t.Fatal(err)
	}
	rootUnit, err := RenderPluginUnit(rootVM)
	if err != nil || !strings.Contains(rootUnit, "User=root\n") {
		t.Fatalf("root unit = %s err=%v", rootUnit, err)
	}

	// $ expansion or specifier % in BinaryAbsPath rejected.
	badVM := vm
	badVM.BinaryAbsPath = "/var/lib/acasa/$EVIL/bin"
	if _, err := RenderPluginUnit(badVM); !errors.Is(err, ErrInvalidUnitPath) {
		t.Errorf("$ in BinaryAbsPath err = %v, want ErrInvalidUnitPath", err)
	}
}
