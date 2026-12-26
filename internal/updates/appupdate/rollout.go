// Package appupdate implements the strict six-step app update, staged rollout,
// crash-safe journal, and automatic/manual rollback state machine described in
// docs/architecture/app-updates.md and docs/design/2026-12-24-app-update-and-rollback.md.
package appupdate

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RolloutRing is the staged rollout wave for an app release.
type RolloutRing string

// Supported rollout rings (5% -> 25% -> remaining 70%).
const (
	RingEarly   RolloutRing = "early"   // first 5% of servers (buckets 0..4)
	RingBroad   RolloutRing = "broad"   // first 30% of servers (5% + next 25%, buckets 0..29)
	RingGeneral RolloutRing = "general" // 100% of servers (buckets 0..99)
)

// RolloutDecision explains whether a server should install a candidate release now.
type RolloutDecision struct {
	Eligible bool
	Bucket   int         // deterministic server bucket in [0, 99]
	Ring     RolloutRing // ring the server falls into for this app+version
	Reason   string      // "security_fix", "ring_match", "waiting_for_ring", or "marked_bad"
}

// Release describes a candidate app version from the curated catalogue.
type Release struct {
	AppID       string
	Version     string
	ActiveRing  RolloutRing
	SecurityFix bool // urgent security fixes skip slow rollout and human-tester wait
	MarkedBad   bool // a version marked bad is never installed
}

// Errors returned by rollout evaluation and the update state machine.
var (
	ErrBadInput          = errors.New("appupdate: invalid update parameters")
	ErrBadVersion        = errors.New("appupdate: version is marked bad and cannot be installed")
	ErrNoRollbackPoint   = errors.New("appupdate: automatic update refused because no rollback point is possible")
	ErrInsufficientSpace = errors.New("appupdate: not enough free disk space for safe update and rollback")
	ErrUpdateInProgress  = errors.New("appupdate: an unfinished update journal exists; run recovery first")
	ErrNoRollbackTarget  = errors.New("appupdate: no unexpired rollback point exists for this app")
	ErrRollbackExpired   = errors.New("appupdate: rollback retention window has expired")
	ErrPlanMismatch      = errors.New("appupdate: manual rollback plan no longer matches the active rollback point")
	ErrPlanStale         = errors.New("appupdate: manual rollback confirmation plan has expired; re-plan to see current data loss")
	ErrInvalidSnapshot   = errors.New("appupdate: snapshotter returned a non-immutable or empty rollback point")
	ErrUnsafeJournal     = errors.New("appupdate: update journal is damaged or unsafe")
)

// ServerBucket computes a deterministic rollout bucket in [0, 99] from the
// server's own random ID, app ID, and version without any external tracking.
func ServerBucket(serverID, appID, version string) (int, error) {
	if !validToken(serverID, 128) || !validAppID(appID) || !validVersion(version) {
		return 0, ErrBadInput
	}
	h := sha256.New()
	_, _ = h.Write([]byte("acasa-appupdate-rollout-v1\x00"))
	_, _ = h.Write([]byte(serverID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(appID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(version))
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	bucket := int(binary.BigEndian.Uint64(sum[:8]) % 100)
	return bucket, nil
}

// BucketRing maps a bucket in [0, 99] to its rollout ring (5% / 25% / 70%).
func BucketRing(bucket int) RolloutRing {
	switch {
	case bucket < 5:
		return RingEarly
	case bucket < 30:
		return RingBroad
	default:
		return RingGeneral
	}
}

// EvaluateRollout decides whether serverID is eligible to install release,
// checking bad-version status first (even security fixes marked bad are refused).
func EvaluateRollout(serverID string, release Release, badVersions map[string]bool) (RolloutDecision, error) {
	bucket, err := ServerBucket(serverID, release.AppID, release.Version)
	if err != nil {
		return RolloutDecision{}, err
	}
	var limit int
	switch release.ActiveRing {
	case RingEarly:
		limit = 5
	case RingBroad:
		limit = 30
	case RingGeneral:
		limit = 100
	default:
		return RolloutDecision{}, ErrBadInput
	}
	ring := BucketRing(bucket)
	if release.MarkedBad || badVersions[release.Version] {
		return RolloutDecision{
			Eligible: false,
			Bucket:   bucket,
			Ring:     ring,
			Reason:   "marked_bad",
		}, ErrBadVersion
	}
	if release.SecurityFix {
		return RolloutDecision{
			Eligible: true,
			Bucket:   bucket,
			Ring:     ring,
			Reason:   "security_fix",
		}, nil
	}
	if bucket < limit {
		return RolloutDecision{
			Eligible: true,
			Bucket:   bucket,
			Ring:     ring,
			Reason:   "ring_match",
		}, nil
	}
	return RolloutDecision{
		Eligible: false,
		Bucket:   bucket,
		Ring:     ring,
		Reason:   "waiting_for_ring",
	}, nil
}

func validAppID(id string) bool {
	if len(id) == 0 || len(id) > 63 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isLower := c >= 'a' && c <= 'z'
		isDigit := c >= '0' && c <= '9'
		if (i == 0 || i == len(id)-1) && !isLower && !isDigit {
			return false
		}
		if !isLower && !isDigit && c != '-' {
			return false
		}
	}
	return true
}

func validVersion(v string) bool {
	if len(v) == 0 || len(v) > 64 {
		return false
	}
	for i := range len(v) {
		c := v[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '+' && c != '-' {
			return false
		}
	}
	return true
}

func validSnapshotID(id string) bool {
	if len(id) == 0 || len(id) > 128 || strings.Contains(id, "..") {
		return false
	}
	for i := range len(id) {
		c := id[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func validToken(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || s != strings.TrimSpace(s) {
		return false
	}
	if !utf8.ValidString(s) || strings.ContainsRune(s, utf8.RuneError) || strings.ContainsFunc(s, unicode.IsControl) {
		return false
	}
	return true
}

func validAbsDataPath(p string) bool {
	if !validToken(p, 4096) || !filepath.IsAbs(p) {
		return false
	}
	clean := filepath.Clean(p)
	return clean != "/" && clean != "."
}

func validDigests(digests map[string]string) bool {
	if len(digests) == 0 {
		return false
	}
	for svc, ref := range digests {
		if !validServiceName(svc) || !validPinnedImageRef(ref) {
			return false
		}
	}
	return true
}

func validServiceName(name string) bool {
	if len(name) == 0 || len(name) > 64 {
		return false
	}
	for i := range len(name) {
		c := name[i]
		isAlphaNum := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validPinnedImageRef(ref string) bool {
	if !validToken(ref, 256) || strings.ContainsAny(ref, " \t\r\n") {
		return false
	}
	repo, hexDigest, ok := strings.Cut(ref, "@sha256:")
	if !ok || repo == "" || strings.Contains(repo, "@") || strings.HasPrefix(repo, "-") {
		return false
	}
	for i := range len(repo) {
		c := repo[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-' || c == '/' || c == ':'
		if !isValid {
			return false
		}
	}
	if len(hexDigest) != 64 {
		return false
	}
	for i := range len(hexDigest) {
		c := hexDigest[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
