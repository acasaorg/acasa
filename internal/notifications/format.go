package notifications

import (
	"fmt"
	"mime"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/acasaorg/acasa/internal/texts"
)

type alertTextKeys struct {
	title string
	body  string
}

// alertCatalog maps stable alert codes to their title and body keys in
// acasa-translations. No sentences live here; everything renders through
// internal/texts.
var alertCatalog = map[string]alertTextKeys{
	"test_alert":                {title: "alertTestTitle", body: "alertTestBody"},
	"disk_space_low":            {title: "alertDiskSpaceLowTitle", body: "alertDiskSpaceLowBody"},
	"disk_space_critical":       {title: "alertDiskSpaceCriticalTitle", body: "alertDiskSpaceCriticalBody"},
	"disk_space_ok":             {title: "alertDiskSpaceOkTitle", body: "alertDiskSpaceOkBody"},
	"disk_readonly":             {title: "alertDiskReadonlyTitle", body: "alertDiskReadonlyBody"},
	"disk_unreadable":           {title: "alertDiskUnreadableTitle", body: "alertDiskUnreadableBody"},
	"disk_writable":             {title: "alertDiskWritableTitle", body: "alertDiskWritableBody"},
	"btrfs_missing_device":      {title: "alertBtrfsMissingDeviceTitle", body: "alertBtrfsMissingDeviceBody"},
	"btrfs_readonly":            {title: "alertBtrfsReadonlyTitle", body: "alertBtrfsReadonlyBody"},
	"btrfs_ok":                  {title: "alertBtrfsOkTitle", body: "alertBtrfsOkBody"},
	"hostd_unavailable":         {title: "alertHostdUnavailableTitle", body: "alertHostdUnavailableBody"},
	"hostd_audit_broken":        {title: "alertHostdAuditBrokenTitle", body: "alertHostdAuditBrokenBody"},
	"hostd_credentials_damaged": {title: "alertHostdCredentialsDamagedTitle", body: "alertHostdCredentialsDamagedBody"},
	"hostd_recovered":           {title: "alertHostdRecoveredTitle", body: "alertHostdRecoveredBody"},
	"database_damaged":          {title: "alertDatabaseDamagedTitle", body: "alertDatabaseDamagedBody"},
	"database_ok":               {title: "alertDatabaseOkTitle", body: "alertDatabaseOkBody"},
	"memory_low":                {title: "alertMemoryLowTitle", body: "alertMemoryLowBody"},
	"memory_ok":                 {title: "alertMemoryOkTitle", body: "alertMemoryOkBody"},
	"clock_wrong":               {title: "alertClockWrongTitle", body: "alertClockWrongBody"},
	"clock_ok":                  {title: "alertClockOkTitle", body: "alertClockOkBody"},
	"backup_failed":             {title: "alertBackupFailedTitle", body: "alertBackupFailedBody"},
	"backup_without_apps":       {title: "alertBackupAppsTitle", body: "alertBackupAppsBody"},
	"backup_late":               {title: "alertBackupLateTitle", body: "alertBackupLateBody"},
	"backup_ok":                 {title: "alertBackupOkTitle", body: "alertBackupOkBody"},
	"app_update_failed":         {title: "alertAppUpdateFailedTitle", body: "alertAppUpdateFailedBody"},
	"app_update_stuck":          {title: "alertAppUpdateStuckTitle", body: "alertAppUpdateStuckBody"},
}

// KnownAlertCodes returns every alert code mapped to shared texts, sorted.
func KnownAlertCodes() []string {
	codes := make([]string, 0, len(alertCatalog))
	for code := range alertCatalog {
		codes = append(codes, code)
	}
	slices.Sort(codes)
	return codes
}

var (
	schemeRe  = regexp.MustCompile(`(?i)\b(https?|ftp|ftps|mailto|javascript|data|tel|file)\s*:(//)?`)
	decimalRe = regexp.MustCompile(`^(\d+)\.(\d+( [KMGT]iB)?)$`) // such as 9.3 GiB
	wwwRe     = regexp.MustCompile(`(?i)\bwww\.`)
)

// sanitizeValue cleans untrusted parameter values so they can never inject
// email headers, HTML markup, bidi overrides, or auto-linked URLs.
func sanitizeValue(raw string) string {
	// Strip control characters (including CR, LF, NUL) and Unicode format/bidi characters.
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		if r == '<' || r == '>' {
			return -1
		}
		return r
	}, raw)
	// Defang URL schemes and www. prefixes so plain-text clients do not auto-link them.
	cleaned = schemeRe.ReplaceAllString(cleaned, "$1 ")
	cleaned = wwwRe.ReplaceAllString(cleaned, "www ")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	return cleaned
}

func formatAlertText(lang string, alert Alert) (subject, body string) {
	normLang, ok := texts.Normalize(lang)
	if !ok {
		normLang = texts.DefaultLanguage
	}

	cleanParams := make(map[string]string, len(alert.Params)+1)
	for k, v := range alert.Params {
		ck := sanitizeValue(k)
		if ck == "" {
			continue
		}
		cleanParams[ck] = sanitizeValue(v)
		if normLang == "ro" {
			cleanParams[ck] = decimalRe.ReplaceAllString(cleanParams[ck], "$1,$2")
		}
	}

	if keys, known := alertCatalog[alert.Code]; known {
		title, okT := texts.Format(normLang, keys.title, cleanParams)
		msg, okB := texts.Format(normLang, keys.body, cleanParams)
		if okT && okB && title != "" && msg != "" {
			return sanitizeHeader(title), msg
		}
	}

	cleanCode := sanitizeValue(alert.Code)
	if cleanCode == "" {
		cleanCode = "unknown"
	}
	fallbackVars := map[string]string{"code": cleanCode}
	title, okT := texts.Format(normLang, "alertUnknownTitle", fallbackVars)
	if !okT || title == "" {
		title = "Server alert: " + cleanCode
	}
	msg, okB := texts.Format(normLang, "alertUnknownBody", fallbackVars)
	if !okB || msg == "" {
		msg = "The server reported " + cleanCode + "."
	}
	if len(cleanParams) > 0 {
		var b strings.Builder
		b.WriteString(msg)
		b.WriteString("\n\n")
		keys := make([]string, 0, len(cleanParams))
		for k := range cleanParams {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, "%s: %s\n", k, cleanParams[k])
		}
		msg = strings.TrimRight(b.String(), "\n")
	}
	return sanitizeHeader(title), msg
}

// encodeEmailHeader strips CR/LF/NUL/CTL and RFC 2047 Q-encodes non-ASCII text
// so subjects with Romanian diacritics are valid RFC 5322 headers.
func encodeEmailHeader(s string) string {
	clean := sanitizeHeader(s)
	return mime.QEncoding.Encode("utf-8", clean)
}
