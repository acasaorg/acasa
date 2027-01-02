package catalogue

import "maps"

// BlockedMap returns a copy of all blocked versions in this verified index,
// keyed by appID -> canonicalVersion -> reason, so callers can persist newly
// learned withdrawals across offline restarts.
func (v *VerifiedIndex) BlockedMap() map[string]map[string]string {
	if len(v.blocked) == 0 {
		return nil
	}
	out := make(map[string]map[string]string, len(v.blocked))
	for appID, vers := range v.blocked {
		m := make(map[string]string, len(vers))
		for canonVer, b := range vers {
			m[canonVer] = b.Reason
		}
		out[appID] = m
	}
	return out
}

// CanonicalVersion returns the normalized version key used for blocklist lookup.
func CanonicalVersion(version string) string {
	return canonicalVersionKey(version)
}

// MergeBlocked merges src into dst (creating dst if nil).
func MergeBlocked(dst, src map[string]map[string]string) map[string]map[string]string {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		dst = make(map[string]map[string]string, len(src))
	}
	for appID, vers := range src {
		if dst[appID] == nil {
			dst[appID] = make(map[string]string, len(vers))
		}
		maps.Copy(dst[appID], vers)
	}
	return dst
}
