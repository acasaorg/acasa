// SPDX-License-Identifier: Apache-2.0

// Package remoteaccess provides Apache-2.0 wire constants, validation helpers,
// and plugin utilities for acasa remote-access providers implementing the
// remote_access.v1alpha1 gRPC contract.
package remoteaccess

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Wire headers exchanged between remote-access provider plugins and acasad's
// gateway. Providers MUST strip any incoming X-Acasa-* headers from external
// callers before adding these headers, and MUST NOT forward requests until
// SetGatewayToken has delivered an in-memory secret token.
const (
	HeaderProvider      = "X-Acasa-Provider"
	HeaderGatewayToken  = "X-Acasa-Gateway-Token" //nolint:gosec // HTTP header name, not a credential
	HeaderPeerRef       = "X-Acasa-Peer-Ref"
	HeaderPublicationID = "X-Acasa-Publication-Id"
)

const (
	maxUnixSunPathBytes = 107
	maxTokenBytes       = 512
	nilUUIDString       = "00000000-0000-0000-0000-000000000000"
)

var (
	providerNameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,30}[a-z0-9])?$`)
	pubIDRe        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	pubNameRe      = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// StripAcasaHeaders removes every X-Acasa-* header (case-insensitive, including
// non-canonical map keys) from h. Providers call this on every external request
// before attaching their own gateway token and peer reference.
func StripAcasaHeaders(h http.Header) {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "x-acasa-") {
			delete(h, k)
		}
	}
}

// HasExternalForwardingHeaders reports whether h carries any proxy forwarding
// header (regardless of empty first values or non-canonical casing) from a
// relay or reverse proxy in front of the provider. Per the remote-access
// contract, providers such as Tailscale must return IDENTITY_KIND_NONE when
// forwarding headers are present.
func HasExternalForwardingHeaders(h http.Header) bool {
	for k, vals := range h {
		if len(vals) == 0 {
			continue
		}
		lk := strings.ToLower(k)
		if lk == "forwarded" || lk == "via" || lk == "x-real-ip" ||
			lk == "true-client-ip" || lk == "cf-connecting-ip" ||
			lk == "x-forwarded" || strings.HasPrefix(lk, "x-forwarded-") {
			return true
		}
	}
	return false
}

func isValidAudience(a v1alpha1.Audience) bool {
	return a == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK || a == v1alpha1.Audience_AUDIENCE_INTERNET
}

func isValidProtocol(p v1alpha1.Protocol) bool {
	return p == v1alpha1.Protocol_PROTOCOL_HTTP || p == v1alpha1.Protocol_PROTOCOL_TCP
}

func isValidIdentityKind(k v1alpha1.IdentityKind) bool {
	switch k {
	case v1alpha1.IdentityKind_IDENTITY_KIND_NONE,
		v1alpha1.IdentityKind_IDENTITY_KIND_USER,
		v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
		v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY:
		return true
	default:
		return false
	}
}

// ValidateCapabilities verifies that a provider's GetCapabilitiesResponse is
// well-formed and advertises valid, non-duplicate audiences, protocols,
// best_identity, and optional JSON object settings_schema.
func ValidateCapabilities(caps *v1alpha1.GetCapabilitiesResponse) error {
	if caps == nil {
		return errors.New("capabilities response is nil")
	}
	if !providerNameRe.MatchString(caps.GetProvider()) {
		return fmt.Errorf("invalid provider name %q", caps.GetProvider())
	}
	if len(caps.GetAudiences()) == 0 {
		return errors.New("provider must declare at least one supported audience")
	}
	seenAud := map[v1alpha1.Audience]bool{}
	for _, a := range caps.GetAudiences() {
		if !isValidAudience(a) {
			return fmt.Errorf("invalid audience %v", a)
		}
		if seenAud[a] {
			return fmt.Errorf("duplicate audience %v", a)
		}
		seenAud[a] = true
	}
	if len(caps.GetProtocols()) == 0 {
		return errors.New("provider must declare at least one supported protocol")
	}
	seenProto := map[v1alpha1.Protocol]bool{}
	for _, p := range caps.GetProtocols() {
		if !isValidProtocol(p) {
			return fmt.Errorf("invalid protocol %v", p)
		}
		if seenProto[p] {
			return fmt.Errorf("duplicate protocol %v", p)
		}
		seenProto[p] = true
	}
	if !isValidIdentityKind(caps.GetBestIdentity()) {
		return fmt.Errorf("invalid best_identity %v", caps.GetBestIdentity())
	}
	if schema := strings.TrimSpace(caps.GetSettingsSchema()); schema != "" {
		var obj map[string]any
		if err := json.Unmarshal([]byte(schema), &obj); err != nil || obj == nil {
			return errors.New("settings_schema must be a valid JSON object")
		}
	}
	return nil
}

// ValidatePublishRequest checks req against both baseline contract rules and
// the provider's declared capabilities (caps is required and fails closed).
// Crucially, a provider MUST refuse any requested audience it does not support
// — it never widens reach (e.g., from AUDIENCE_PRIVATE_NETWORK to AUDIENCE_INTERNET).
func ValidatePublishRequest(req *v1alpha1.PublishRequest, caps *v1alpha1.GetCapabilitiesResponse) error {
	if req == nil {
		return errors.New("publish request is nil")
	}
	if caps == nil {
		return errors.New("provider capabilities are required to validate publish request")
	}
	if !pubIDRe.MatchString(req.GetId()) {
		return fmt.Errorf("invalid publication id %q", req.GetId())
	}
	if !pubNameRe.MatchString(req.GetName()) {
		return fmt.Errorf("invalid publication name %q", req.GetName())
	}
	if !isValidAudience(req.GetAudience()) {
		return fmt.Errorf("invalid audience %v", req.GetAudience())
	}
	if !isValidProtocol(req.GetProtocol()) {
		return fmt.Errorf("invalid protocol %v", req.GetProtocol())
	}
	if req.GetPort() > 65535 {
		return fmt.Errorf("port %d out of range", req.GetPort())
	}
	if err := validateUnixSocketTarget(req.GetTarget()); err != nil {
		return err
	}
	if !slices.Contains(caps.GetAudiences(), req.GetAudience()) {
		return fmt.Errorf("provider %q does not support audience %s (refusing to widen reach)", caps.GetProvider(), req.GetAudience())
	}
	if !slices.Contains(caps.GetProtocols(), req.GetProtocol()) {
		return fmt.Errorf("provider %q does not support protocol %s", caps.GetProvider(), req.GetProtocol())
	}
	return nil
}

// ValidateMakeDeviceRequest checks that caps declares manages_devices == true
// and req carries a non-zero device number (chosen by acasad, never reused).
// Providers must additionally enforce their own tunnel subnet upper bound.
func ValidateMakeDeviceRequest(req *v1alpha1.MakeDeviceRequest, caps *v1alpha1.GetCapabilitiesResponse) error {
	if req == nil {
		return errors.New("make device request is nil")
	}
	if caps == nil || !caps.GetManagesDevices() {
		return errors.New("provider does not support managed devices")
	}
	if req.GetNumber() == 0 {
		return errors.New("device number must be greater than zero")
	}
	return nil
}

// ValidateSetDevicesRequest checks that caps declares manages_devices == true
// and verifies a full WireGuard/managed-device allowlist: refuses duplicate
// device keys (subjects), duplicate or zero device numbers, malformed or
// zero subjects, and invalid or duplicate publication IDs.
func ValidateSetDevicesRequest(req *v1alpha1.SetDevicesRequest, caps *v1alpha1.GetCapabilitiesResponse) error {
	if req == nil {
		return errors.New("set devices request is nil")
	}
	if caps == nil || !caps.GetManagesDevices() {
		return errors.New("provider does not support managed devices")
	}
	seenSubjects := make(map[string]bool, len(req.GetDevices()))
	seenNumbers := make(map[uint32]bool, len(req.GetDevices()))
	for _, dev := range req.GetDevices() {
		if dev == nil {
			return errors.New("device entry is nil")
		}
		subj := dev.GetSubject()
		if !isStrictIDToken(subj) || isZeroID(subj) {
			return fmt.Errorf("invalid device subject %q", subj)
		}
		if seenSubjects[subj] {
			return fmt.Errorf("duplicate device subject %q", subj)
		}
		seenSubjects[subj] = true

		num := dev.GetNumber()
		if num == 0 {
			return fmt.Errorf("device %q has zero number", subj)
		}
		if seenNumbers[num] {
			return fmt.Errorf("duplicate device number %d", num)
		}
		seenNumbers[num] = true

		seenPubs := make(map[string]bool, len(dev.GetPublicationIds()))
		for _, pid := range dev.GetPublicationIds() {
			if !pubIDRe.MatchString(pid) {
				return fmt.Errorf("device %q has invalid publication id %q", subj, pid)
			}
			if seenPubs[pid] {
				return fmt.Errorf("device %q has duplicate publication id %q", subj, pid)
			}
			seenPubs[pid] = true
		}
	}
	return nil
}

func validateUnixSocketTarget(target string) error {
	if target == "" || target == "/" || !path.IsAbs(target) || path.Clean(target) != target {
		return fmt.Errorf("invalid gateway target socket path %q", target)
	}
	if len(target) > maxUnixSunPathBytes {
		return fmt.Errorf("gateway target socket path exceeds %d bytes", maxUnixSunPathBytes)
	}
	for _, r := range target {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return fmt.Errorf("invalid character in gateway target socket path %q", target)
		}
	}
	return nil
}

// CanAutoSignIn reports whether an IdentifyPeerResponse may match an account
// automatically without manual device linking. Enforces all contract rules
// including realm requirement, non-zero permanent ID, clean must_match, and
// refusal of mutable email/display-name IDs (docs/design/2026-12-24-more-remote-access-providers.md):
//   - Kind must be IDENTITY_KIND_USER.
//   - Subject and Realm must be valid UTF-8, bounded, non-empty, clean (no controls,
//     invisible Cf format chars, or line separators), and non-zero ("0", "00", "0x0", nil UUID).
//   - Subject must not contain whitespace, '@' or fullwidth '＠', and must not equal
//     email or display_name after NFC normalization and case-folding.
//   - MustMatch, when non-empty, must be clean and bounded.
func CanAutoSignIn(resp *v1alpha1.IdentifyPeerResponse) bool {
	if resp == nil || resp.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER {
		return false
	}
	subj := resp.GetSubject()
	if !isStrictIDToken(subj) || isZeroID(subj) || strings.ContainsAny(subj, "@\uff20") {
		return false
	}
	realm := resp.GetRealm()
	if !isCleanTextToken(realm) || isZeroID(realm) {
		return false
	}
	if mm := resp.GetMustMatch(); mm != "" && !isCleanTextToken(mm) {
		return false
	}

	normSubj := norm.NFC.String(subj)
	if email := strings.TrimSpace(resp.GetEmail()); email != "" {
		if strings.EqualFold(normSubj, norm.NFC.String(email)) {
			return false
		}
	}
	if name := strings.TrimSpace(resp.GetDisplayName()); name != "" {
		if strings.EqualFold(normSubj, norm.NFC.String(name)) {
			return false
		}
	}
	return true
}

// isStrictIDToken rejects empty, oversized, invalid UTF-8, whitespace,
// controls (C0/C1), format chars (Cf, e.g. ZWSP/BOM/RLO), and line separators.
func isStrictIDToken(s string) bool {
	if s == "" || len(s) > maxTokenBytes || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

// isCleanTextToken allows single-line trimmed tokens (such as realm or must_match)
// while rejecting leading/trailing whitespace, controls, Cf format chars, and line separators.
func isCleanTextToken(s string) bool {
	if s == "" || len(s) > maxTokenBytes || !utf8.ValidString(s) || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) {
			return false
		}
	}
	return true
}

// isZeroID rejects "0", all-zero numeric forms ("00", "+0", "-0", "0x0"), and the nil UUID.
func isZeroID(s string) bool {
	if s == "0" || strings.EqualFold(s, nilUUIDString) {
		return true
	}
	if n, err := strconv.ParseInt(s, 0, 64); err == nil && n == 0 {
		return true
	}
	return false
}
