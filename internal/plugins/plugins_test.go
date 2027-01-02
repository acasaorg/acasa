package plugins

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestVerificationChecksumsAndHardenedUnit(t *testing.T) {
	t.Parallel()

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
	listed := func(raw []byte) VerifyOptions {
		sum := sha256.Sum256(raw)
		return VerifyOptions{SHA256: hex.EncodeToString(sum[:])}
	}

	// 1. A plugin in the list passes and binds verified BinaryAbsPath.
	vm, err := ParseAndVerifyManifest(validJSON, pluginDir, listed(validJSON))
	if err != nil {
		t.Fatalf("listed manifest failed: %v", err)
	}
	if !vm.Listed || vm.RequiresStepUp || !vm.FullControlWarning || vm.BinaryAbsPath != binPath {
		t.Errorf("unexpected VerifiedManifest: %+v", vm)
	}

	// 2. A listed manifest with a WRONG binary_sha256 MUST fail with ErrBinaryDigest!
	wrongDigestJSON := makeManifest("bin/tailscale-plugin", strings.Repeat("0", 64), false, "")
	if _, err := ParseAndVerifyManifest(wrongDigestJSON, pluginDir, listed(wrongDigestJSON)); !errors.Is(err, ErrBinaryDigest) {
		t.Fatalf("binary digest mismatch err = %v, want ErrBinaryDigest", err)
	}

	// 3. Another plugin is refused unless AllowUnlisted is explicitly true; when allowed sets RequiresStepUp=true.
	if _, err := ParseAndVerifyManifest(validJSON, pluginDir, VerifyOptions{}); !errors.Is(err, ErrUnlistedRefused) {
		t.Fatalf("unlisted without opt-in err = %v, want ErrUnlistedRefused", err)
	}
	unlistedVM, err := ParseAndVerifyManifest(validJSON, pluginDir, VerifyOptions{AllowUnlisted: true})
	if err != nil || unlistedVM.Listed || !unlistedVM.RequiresStepUp {
		t.Fatalf("unlisted with opt-in = %+v, %v", unlistedVM, err)
	}

	// 4. One byte more than in the list.
	if _, err := ParseAndVerifyManifest(append(validJSON, '\n'), pluginDir, listed(validJSON)); !errors.Is(err, ErrManifestDigest) {
		t.Fatalf("changed manifest err = %v, want ErrManifestDigest", err)
	}

	// 5. Reject JS bundle unknown field, duplicate JSON key, $ref in schema, bad semver, unsupported kind.
	for name, raw := range map[string][]byte{
		"js-bundle":  makeManifest("bin/tailscale-plugin", binHex, false, `,"js_bundle":"app.js"`),
		"dup-key":    []byte(`{"id":"a","id":"b","name":"A","version":"1.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`),
		"schema-ref": []byte(`{"id":"ts","name":"TS","version":"1.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `","settings_schema":{"type":"object","$ref":"https://evil.example/s"}}`),
		"bad-semver": []byte(`{"id":"ts","name":"TS","version":"01.0.0","kind":"remote_access","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`),
	} {
		if _, err := ParseAndVerifyManifest(raw, pluginDir, VerifyOptions{AllowUnlisted: true}); !errors.Is(err, ErrInvalidManifest) {
			t.Errorf("%s err = %v, want ErrInvalidManifest", name, err)
		}
	}
	badKind := []byte(`{"id":"foo","name":"Foo","version":"1.0.0","kind":"storage_driver","binary":"bin/tailscale-plugin","binary_sha256":"` + binHex + `"}`)
	if _, err := ParseAndVerifyManifest(badKind, pluginDir, VerifyOptions{AllowUnlisted: true}); !errors.Is(err, ErrUnsupportedKind) {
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
		if _, err := ParseAndVerifyManifest(raw, pluginDir, VerifyOptions{AllowUnlisted: true}); !errors.Is(err, ErrUnsafeBinary) {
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
	rootVM, err := ParseAndVerifyManifest(rootManifest, pluginDir, VerifyOptions{AllowUnlisted: true})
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
