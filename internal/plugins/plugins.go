// Package plugins parses and validates plugin.json manifests, verifies Ed25519
// catalogue signatures and binary SHA-256 integrity, and renders hardened
// systemd acasa-plugin@<id> units. docs/architecture/plugins.md explains the rules.
package plugins

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/acasaorg/acasa/internal/brand"
)

const (
	// KindRemoteAccess is the only public plugin kind supported in v1.
	KindRemoteAccess = "remote_access"
	maxManifestBytes = 64 << 10
	maxStatusCards   = 16
	maxCardFields    = 16
	maxSchemaDepth   = 12
	sigDomainPrefix  = "acasa-plugin-manifest-v1\n"
)

// Sentinel errors returned by package plugins.
var (
	ErrInvalidManifest = errors.New("invalid plugin manifest")
	ErrUnsupportedKind = errors.New("unsupported plugin kind (only remote_access is public in v1)")
	ErrBadSignature    = errors.New("plugin signature verification failed")
	ErrUnsignedRefused = errors.New("unsigned plugin requires explicit allowUnsigned opt-in and admin step-up")
	ErrBinaryDigest    = errors.New("plugin binary SHA-256 digest does not match manifest")
	ErrUnsafeBinary    = errors.New("plugin binary failed containment, symlink, permission, or executable check")
	ErrInvalidUnitPath = errors.New("invalid systemd unit path")
)

var (
	pluginIDRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	semverRe     = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)
	sha256HexRe  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	cardKeyRe    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	unitPathRe   = regexp.MustCompile(`^/[A-Za-z0-9/._-]+$`)
	relBinPathRe = regexp.MustCompile(`^[A-Za-z0-9/._-]+$`)
)

// StatusCardDef declaratively defines one status card rendered by acasa's web UI
// (plugins bring zero JavaScript of their own in v1).
type StatusCardDef struct {
	ID       string   `json:"id"`
	TitleKey string   `json:"title_key"`
	Fields   []string `json:"fields"`
}

// Manifest is the strict schema of a plugin's plugin.json. Unknown fields
// (such as custom JavaScript bundles or mount hooks) are rejected.
type Manifest struct {
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Version        string          `json:"version"`
	Kind           string          `json:"kind"`
	Description    string          `json:"description,omitempty"`
	Binary         string          `json:"binary"`        // relative path inside plugin dir
	BinarySHA256   string          `json:"binary_sha256"` // 64 lowercase hex SHA-256 digest of Binary
	RequiresRoot   bool            `json:"requires_root,omitempty"`
	SettingsSchema json.RawMessage `json:"settings_schema,omitempty"`
	StatusCards    []StatusCardDef `json:"status_cards,omitempty"`
}

// VerifiedManifest carries the parsed Manifest along with its verified binary
// absolute path, digest, and trust/warning metadata.
type VerifiedManifest struct {
	Manifest           Manifest
	BinaryAbsPath      string // verified clean absolute path to Binary inside pluginDir
	Signed             bool
	RequiresStepUp     bool // unsigned plugins always require admin step-up verification
	FullControlWarning bool // always true: plugins are unsandboxed ("This plugin can control your whole server")
}

// SignManifest produces a domain-separated Ed25519 signature over raw manifest bytes.
func SignManifest(priv ed25519.PrivateKey, rawManifest []byte) []byte {
	msg := make([]byte, 0, len(sigDomainPrefix)+len(rawManifest))
	msg = append(msg, sigDomainPrefix...)
	msg = append(msg, rawManifest...)
	return ed25519.Sign(priv, msg)
}

// VerifyOptions controls manifest signature verification policy.
type VerifyOptions struct {
	TrustedKeys   []ed25519.PublicKey
	AllowUnsigned bool // must be explicitly true to accept unsigned manifests (sets RequiresStepUp=true)
}

// ParseAndVerifyManifest strictly decodes plugin.json (rejecting unknown and
// duplicate JSON keys), verifies the Ed25519 signature FIRST (before touching
// the filesystem), validates all manifest fields, opens the plugin binary
// component-wise without following any symlinks, verifies permissions/no-setuid
// and exact SHA-256 digest over the opened FD, and returns VerifiedManifest.
func ParseAndVerifyManifest(raw []byte, pluginDir string, signature []byte, opts VerifyOptions) (VerifiedManifest, error) {
	if len(raw) == 0 || len(raw) > maxManifestBytes {
		return VerifiedManifest{}, fmt.Errorf("%w: manifest size out of bounds", ErrInvalidManifest)
	}
	if err := checkNoDuplicateJSONKeys(raw); err != nil {
		return VerifiedManifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}

	// Verify signature BEFORE probing filesystem paths.
	signed := false
	if len(signature) > 0 {
		if len(signature) != ed25519.SignatureSize {
			return VerifiedManifest{}, ErrBadSignature
		}
		msg := make([]byte, 0, len(sigDomainPrefix)+len(raw))
		msg = append(msg, sigDomainPrefix...)
		msg = append(msg, raw...)
		for _, pub := range opts.TrustedKeys {
			if len(pub) == ed25519.PublicKeySize && ed25519.Verify(pub, msg, signature) {
				signed = true
				break
			}
		}
		if !signed {
			return VerifiedManifest{}, ErrBadSignature
		}
	} else if !opts.AllowUnsigned {
		return VerifiedManifest{}, ErrUnsignedRefused
	}

	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		return VerifiedManifest{}, fmt.Errorf("%w: %w", ErrInvalidManifest, err)
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		return VerifiedManifest{}, fmt.Errorf("%w: trailing JSON data", ErrInvalidManifest)
	}

	if err := validateManifestFields(m); err != nil {
		return VerifiedManifest{}, err
	}

	binAbs, err := verifyPluginBinary(pluginDir, m.Binary, m.BinarySHA256)
	if err != nil {
		return VerifiedManifest{}, err
	}

	return VerifiedManifest{
		Manifest:           m,
		BinaryAbsPath:      binAbs,
		Signed:             signed,
		RequiresStepUp:     !signed,
		FullControlWarning: true, // docs/architecture/plugins.md: there is no sandbox
	}, nil
}

func validateManifestFields(m Manifest) error {
	if !pluginIDRe.MatchString(m.ID) {
		return fmt.Errorf("%w: invalid id %q", ErrInvalidManifest, m.ID)
	}
	if err := checkDisplayText(m.Name, 1, 64); err != nil {
		return fmt.Errorf("%w: name: %w", ErrInvalidManifest, err)
	}
	if m.Description != "" {
		if err := checkDisplayText(m.Description, 1, 256); err != nil {
			return fmt.Errorf("%w: description: %w", ErrInvalidManifest, err)
		}
	}
	if !semverRe.MatchString(m.Version) {
		return fmt.Errorf("%w: invalid semver %q", ErrInvalidManifest, m.Version)
	}
	if m.Kind != KindRemoteAccess {
		return fmt.Errorf("%w: %q", ErrUnsupportedKind, m.Kind)
	}
	if !sha256HexRe.MatchString(m.BinarySHA256) {
		return fmt.Errorf("%w: binary_sha256 must be 64 lowercase hex chars", ErrInvalidManifest)
	}
	if len(bytes.TrimSpace(m.SettingsSchema)) > 0 {
		var obj map[string]any
		if err := json.Unmarshal(m.SettingsSchema, &obj); err != nil || obj == nil {
			return fmt.Errorf("%w: settings_schema must be a JSON object", ErrInvalidManifest)
		}
		if typ, _ := obj["type"].(string); typ != "object" {
			return fmt.Errorf("%w: settings_schema root type must be \"object\"", ErrInvalidManifest)
		}
		if err := validateSchemaTree(obj, 0); err != nil {
			return fmt.Errorf("%w: settings_schema: %w", ErrInvalidManifest, err)
		}
	}
	if len(m.StatusCards) > maxStatusCards {
		return fmt.Errorf("%w: too many status_cards", ErrInvalidManifest)
	}
	seenCards := map[string]bool{}
	for _, c := range m.StatusCards {
		if !cardKeyRe.MatchString(c.ID) || !cardKeyRe.MatchString(c.TitleKey) || len(c.Fields) == 0 || len(c.Fields) > maxCardFields {
			return fmt.Errorf("%w: invalid status card %q", ErrInvalidManifest, c.ID)
		}
		if seenCards[c.ID] {
			return fmt.Errorf("%w: duplicate status card %q", ErrInvalidManifest, c.ID)
		}
		seenCards[c.ID] = true
		seenFields := map[string]bool{}
		for _, f := range c.Fields {
			if !cardKeyRe.MatchString(f) || seenFields[f] {
				return fmt.Errorf("%w: invalid or duplicate status card field %q", ErrInvalidManifest, f)
			}
			seenFields[f] = true
		}
	}
	return nil
}

func validateSchemaTree(v any, depth int) error {
	if depth > maxSchemaDepth {
		return errors.New("schema nesting too deep")
	}
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			if k == "$ref" || k == "$dynamicRef" {
				return errors.New("$ref is not allowed in plugin settings_schema")
			}
			if err := validateSchemaTree(val, depth+1); err != nil {
				return err
			}
		}
	case []any:
		for _, elem := range x {
			if err := validateSchemaTree(elem, depth+1); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkDisplayText(s string, minLen, maxLen int) error {
	trimmed := strings.TrimSpace(s)
	if len(trimmed) < minLen || len(trimmed) > maxLen {
		return errors.New("length out of bounds")
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return errors.New("control characters are not allowed")
		}
	}
	return nil
}

func verifyPluginBinary(pluginDir, relBinary, wantSHA256 string) (string, error) {
	if !filepath.IsAbs(pluginDir) || filepath.Clean(pluginDir) != pluginDir || !unitPathRe.MatchString(pluginDir) {
		return "", fmt.Errorf("%w: invalid pluginDir", ErrUnsafeBinary)
	}
	if !relBinPathRe.MatchString(relBinary) || strings.HasPrefix(relBinary, "/") {
		return "", ErrUnsafeBinary
	}
	for seg := range strings.SplitSeq(relBinary, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", ErrUnsafeBinary
		}
	}
	cleaned := path.Clean(relBinary)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || cleaned != relBinary {
		return "", ErrUnsafeBinary
	}

	// Refuse symlinked or group/world-writable pluginDir.
	dirInfo, err := os.Lstat(pluginDir)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnsafeBinary, err)
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 || dirInfo.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("%w: pluginDir must be a non-symlink, non-group/world-writable directory", ErrUnsafeBinary)
	}

	root, err := os.OpenRoot(pluginDir)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnsafeBinary, err)
	}
	defer func() { _ = root.Close() }()

	// Walk every component with root.Lstat so intermediate symlinks & writable dirs are refused.
	parts := strings.Split(cleaned, "/")
	cur := ""
	for i, seg := range parts {
		if cur == "" {
			cur = seg
		} else {
			cur = cur + "/" + seg
		}
		st, err := root.Lstat(cur)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrUnsafeBinary, err)
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: component %q is a symlink", ErrUnsafeBinary, cur)
		}
		if st.Mode().Perm()&0o022 != 0 {
			return "", fmt.Errorf("%w: component %q is group/world-writable", ErrUnsafeBinary, cur)
		}
		if i < len(parts)-1 && !st.IsDir() {
			return "", fmt.Errorf("%w: parent %q is not a directory", ErrUnsafeBinary, cur)
		}
	}

	lst, err := root.Lstat(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnsafeBinary, err)
	}
	if !lst.Mode().IsRegular() || lst.Mode()&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 {
		return "", fmt.Errorf("%w: binary must be a plain regular file without setuid/setgid/sticky", ErrUnsafeBinary)
	}
	if lst.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("%w: binary is not executable", ErrUnsafeBinary)
	}

	f, err := root.Open(cleaned)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrUnsafeBinary, err)
	}
	defer func() { _ = f.Close() }()
	fst, err := f.Stat()
	if err != nil || !os.SameFile(lst, fst) {
		return "", fmt.Errorf("%w: binary changed during verification", ErrUnsafeBinary)
	}

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("%w: hash binary: %w", ErrUnsafeBinary, err)
	}
	gotHex := hex.EncodeToString(h.Sum(nil))
	if subtle.ConstantTimeCompare([]byte(gotHex), []byte(wantSHA256)) != 1 {
		return "", ErrBinaryDigest
	}

	return filepath.Join(pluginDir, filepath.FromSlash(cleaned)), nil
}

// RenderPluginUnit renders a hardened systemd unit for acasa-plugin@<id>.service
// from a VerifiedManifest. StateDirectory is isolated from the root-owned
// binary install tree so a non-root plugin cannot modify its own executable.
func RenderPluginUnit(vm VerifiedManifest) (string, error) {
	m := vm.Manifest
	if !pluginIDRe.MatchString(m.ID) {
		return "", fmt.Errorf("%w: invalid id %q", ErrInvalidManifest, m.ID)
	}
	if !isSafeUnitPath(vm.BinaryAbsPath) {
		return "", fmt.Errorf("%w: binary %q", ErrInvalidUnitPath, vm.BinaryAbsPath)
	}
	socketPath := fmt.Sprintf("/run/acasa/plugins/%s/rpc.sock", m.ID)
	if !isSafeUnitPath(socketPath) {
		return "", fmt.Errorf("%w: socket %q", ErrInvalidUnitPath, socketPath)
	}

	var serviceSecurity string
	if m.RequiresRoot {
		serviceSecurity = "User=root\nUMask=0077\n"
	} else {
		serviceSecurity = "DynamicUser=yes\n" +
			"Group=acasa\n" +
			"NoNewPrivileges=yes\n" +
			"RestrictSUIDSGID=yes\n" +
			"CapabilityBoundingSet=\n" +
			"ProtectSystem=strict\n" +
			"ProtectHome=yes\n" +
			"PrivateTmp=yes\n" +
			"UMask=0077\n"
	}

	return fmt.Sprintf("[Unit]\nDescription=%s plugin %s\nWants=network-online.target\nAfter=network-online.target\n\n[Service]\nType=simple\n%sExecStart=%s --socket %s\nRestart=on-failure\nRestartSec=5s\nStateDirectory=acasa/plugin-state/%s\nStateDirectoryMode=0700\nRuntimeDirectory=acasa/plugins/%s\nRuntimeDirectoryMode=0750\n\n[Install]\nWantedBy=multi-user.target\n",
		brand.Name, m.ID, serviceSecurity, vm.BinaryAbsPath, socketPath, m.ID, m.ID), nil
}

func isSafeUnitPath(p string) bool {
	if p == "" || p == "/" || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return false
	}
	return unitPathRe.MatchString(p)
}

func checkNoDuplicateJSONKeys(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	return checkJSONObjectNoDups(dec)
}

func checkJSONObjectNoDups(dec *json.Decoder) error {
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			kTok, err := dec.Token()
			if err != nil {
				return err
			}
			key, ok := kTok.(string)
			if !ok {
				return errors.New("non-string JSON key")
			}
			if seen[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = true
			if err := checkJSONObjectNoDups(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume '}'
		return err
	case '[':
		for dec.More() {
			if err := checkJSONObjectNoDups(dec); err != nil {
				return err
			}
		}
		_, err := dec.Token() // consume ']'
		return err
	default:
		return nil
	}
}
