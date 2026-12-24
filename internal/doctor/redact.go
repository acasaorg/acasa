package doctor

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

const redacted = "[REDACTED]"

var (
	// Multi-line PEM private key blocks, including ones truncated before their END marker.
	rePEMBlock = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----(?:.*?-----END [A-Z0-9 ]*PRIVATE KEY-----|.*)`)

	// Password hashes: Argon2, bcrypt, SHA-crypt, yescrypt.
	rePasswordHash = regexp.MustCompile(`\$(?:argon2(?:id|i|d)|2[aby]|5|6|y)\$[^\s"'` + "`" + `,\}\]]+`)

	// JSON Web Tokens (three base64url segments starting with eyJ).
	reJWT = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{4,}\.eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9_-]{4,}\b`)

	// Authorization / Cookie / Set-Cookie / API-key HTTP headers (any auth scheme).
	reAuthHeader   = regexp.MustCompile(`(?im)\b(Authorization\s*:\s*[A-Za-z0-9_-]+\s+)([^\r\n]+)`)
	reCookieHeader = regexp.MustCompile(`(?im)\b((?:Set-)?Cookie\s*:\s*)([^\r\n]+)`)
	reAPIKeyHeader = regexp.MustCompile(`(?im)\b(X-(?:Api-Key|Auth-Token|Session-Token)\s*:\s*)([^\r\n]+)`)

	// acasa session cookies anywhere in text.
	reSessionCookie = regexp.MustCompile(`((?:__Host-)?acasa_session=)([^\s;,"']+)`)

	// Standalone "Bearer <token>" or "Basic <base64>" outside full header lines.
	reBearerToken = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+([A-Za-z0-9._~+/=-]{8,})`)

	// Credentials embedded in URLs: scheme://user:pass@host
	reURLCreds = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^/\s:@]+:)([^/\s@]+)(@)`)

	// Secret URL query and fragment parameters (sign-in links, reset tokens, API keys).
	reURLQuerySecret = regexp.MustCompile(`(?i)([?&#](?:token|code|setup_code|setup-code|secret|key|password|passwd|passphrase|session|auth|sig|signature|access_token|refresh_token|api_key|apikey|client_secret)=)([^&#\s"'<>]+)`)

	// Known vendor and service token prefixes, including acasa session tokens.
	reTokenPrefix = regexp.MustCompile(`\b(?:acasa_[A-Za-z0-9_-]{16,}|tskey-(?:auth|api|client|ephemeral)-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|AKIA[0-9A-Z]{16}|sk_(?:live|test)_[A-Za-z0-9]{16,}|sk-[A-Za-z0-9_-]{20,}|xox[baprs]-[A-Za-z0-9-]{10,})\b`)

	// acasa one-time setup codes (case-insensitive, matching hostd.hashCode).
	reSetupCode = regexp.MustCompile(`(?i)\b[ABCDEFGHJKMNPQRSTVWXYZ23456789]{4}-[ABCDEFGHJKMNPQRSTVWXYZ23456789]{4}-[ABCDEFGHJKMNPQRSTVWXYZ23456789]{4}\b`)

	// Secret key names used in JSON fields and log key=value pairs.
	reSecretKeyName = regexp.MustCompile(`(?i)(?:password|passwd|passphrase|secret|token|api_?key|setup[_-]code|code_sha256|recovery_?key|private_?key|cookie|credential|authorization)`)

	// JSON string secret fields (fallback for malformed JSON fragments in plain logs).
	reJSONSecret = regexp.MustCompile(`(?i)("[^"]*(?:password|passwd|passphrase|secret|token|api_?key|setup[_-]code|code_sha256|recovery_?key|private_?key|cookie|credential|authorization)[^"]*"\s*:\s*")([^"\\]*(?:\\.[^"\\]*)*)(")`)

	// Key=value or key: value secret pairs in logs (supports escaped quotes, prefixes, suffixes, plurals).
	reKVSecret = regexp.MustCompile(`(?i)\b([a-z0-9_.-]*(?:password|passwd|passphrase|secret|token|api_?key|setup[_-]code|code_sha256|recovery_?key|private_?key|cookie|credential)[a-z0-9_.-]*\s*[=:]\s*)(?:"(?:\\.|[^"\\\r\n])*"|'(?:\\.|[^'\\\r\n])*'|[^\s,;'"\}\]]+)`)
)

// Redact removes passwords, tokens, hashes, private keys, cookies, setup codes
// and sign-in link parameters from text so it is safe to share.
func Redact(s string) string {
	if s == "" {
		return s
	}
	s = rePEMBlock.ReplaceAllString(s, redacted)
	s = rePasswordHash.ReplaceAllString(s, redacted)
	s = reJWT.ReplaceAllString(s, redacted)
	s = reAuthHeader.ReplaceAllString(s, "${1}"+redacted)
	s = reCookieHeader.ReplaceAllString(s, "${1}"+redacted)
	s = reAPIKeyHeader.ReplaceAllString(s, "${1}"+redacted)
	s = reSessionCookie.ReplaceAllString(s, "${1}"+redacted)
	s = reBearerToken.ReplaceAllString(s, "${1} "+redacted)
	s = reURLCreds.ReplaceAllString(s, "${1}"+redacted+"${3}")
	s = reURLQuerySecret.ReplaceAllString(s, "${1}"+redacted)
	s = reTokenPrefix.ReplaceAllString(s, redacted)
	s = reSetupCode.ReplaceAllString(s, redacted)
	s = reJSONSecret.ReplaceAllString(s, "${1}"+redacted+"${3}")
	s = reKVSecret.ReplaceAllStringFunc(s, func(match string) string {
		sub := reKVSecret.FindStringSubmatchIndex(match)
		if len(sub) < 4 {
			return redacted
		}
		prefix := match[sub[2]:sub[3]]
		rest := match[sub[3]:]
		if rest == `""` || rest == `''` || strings.TrimSpace(rest) == redacted {
			return match
		}
		if strings.HasPrefix(rest, `"`) && strings.HasSuffix(rest, `"`) {
			return prefix + `"` + redacted + `"`
		}
		if strings.HasPrefix(rest, `'`) && strings.HasSuffix(rest, `'`) {
			return prefix + `'` + redacted + `'`
		}
		return prefix + redacted
	})
	return s
}

// RedactBytes scrubs secrets from raw bytes.
func RedactBytes(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	return []byte(Redact(string(b)))
}

// redactJSON parses raw JSON, redacts every string value and any value under a
// secret key name without disturbing JSON syntax, and re-marshals it. If raw
// is not valid JSON, it falls back to RedactBytes.
func redactJSON(raw []byte, indent bool) []byte {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return RedactBytes(raw)
	}
	clean := redactJSONValue(v)
	var (
		out []byte
		err error
	)
	if indent {
		out, err = json.MarshalIndent(clean, "", "  ")
	} else {
		out, err = json.Marshal(clean)
	}
	if err != nil {
		return RedactBytes(raw)
	}
	return append(out, '\n')
}

// redactJSONL redacts each line of a JSON Lines document independently.
func redactJSONL(raw []byte) []byte {
	var out bytes.Buffer
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var v any
		if err := json.Unmarshal(trimmed, &v); err == nil {
			if encoded, err := json.Marshal(redactJSONValue(v)); err == nil {
				out.Write(encoded)
				out.WriteByte('\n')
				continue
			}
		}
		out.Write(RedactBytes(trimmed))
		out.WriteByte('\n')
	}
	return out.Bytes()
}

func redactJSONValue(v any) any {
	switch x := v.(type) {
	case string:
		return Redact(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if reSecretKeyName.MatchString(k) {
				if s, ok := val.(string); ok && s == "" {
					out[k] = ""
				} else {
					out[k] = redacted
				}
				continue
			}
			out[k] = redactJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = redactJSONValue(item)
		}
		return out
	default:
		return v
	}
}
