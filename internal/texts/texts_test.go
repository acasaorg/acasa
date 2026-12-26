package texts

import (
	"strings"
	"testing"
)

func TestRomanianAndEnglishPlurals(t *testing.T) {
	t.Parallel()

	roCases := []struct {
		count string
		want  string
	}{
		{"0", "0 fișiere"},
		{"1", "1 fișier"},
		{"2", "2 fișiere"},
		{"5", "5 fișiere"},
		{"19", "19 fișiere"},
		{"20", "20 de fișiere"},
		{"21", "21 de fișiere"},
		{"99", "99 de fișiere"},
		{"100", "100 de fișiere"},
		{"101", "101 fișiere"},
		{"119", "119 fișiere"},
		{"120", "120 de fișiere"},
		{"1.5", "1.5 fișiere"},
	}
	for _, tc := range roCases {
		got, ok := Format("ro", "exampleFileCount", map[string]string{"count": tc.count})
		if !ok || got != tc.want {
			t.Errorf("ro exampleFileCount(%s) = (%q, %v), want (%q, true)", tc.count, got, ok, tc.want)
		}
	}

	enCases := []struct {
		count string
		want  string
	}{
		{"0", "0 files"},
		{"1", "1 file"},
		{"2", "2 files"},
		{"20", "20 files"},
	}
	for _, tc := range enCases {
		got, ok := Format("en", "exampleFileCount", map[string]string{"count": tc.count})
		if !ok || got != tc.want {
			t.Errorf("en exampleFileCount(%s) = (%q, %v), want (%q, true)", tc.count, got, ok, tc.want)
		}
	}
}

func TestBtrfsPluralAlerts(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		lang  string
		count string
		want  string
	}{
		{"en", "1", "1 disk is missing from a Btrfs pool"},
		{"en", "2", "2 disks are missing from a Btrfs pool"},
		{"en", "20", "20 disks are missing from a Btrfs pool"},
		{"ro", "1", "1 disc lipsește dintr-un grup de discuri Btrfs"},
		{"ro", "2", "2 discuri lipsesc dintr-un grup de discuri Btrfs"},
		{"ro", "20", "20 de discuri lipsesc dintr-un grup de discuri Btrfs"},
	} {
		got, ok := Format(tc.lang, "alertBtrfsMissingDeviceTitle", map[string]string{"count": tc.count})
		if !ok || got != tc.want {
			t.Errorf("%s btrfs(%s) = (%q, %v), want (%q, true)", tc.lang, tc.count, got, ok, tc.want)
		}
	}
}

func TestFallbacksAndMissingVarsNeverCrash(t *testing.T) {
	t.Parallel()

	// Unknown language falls back to English.
	got, ok := Format("fr", "alertTestTitle", nil)
	if !ok || got != "Test alert from acasa" {
		t.Fatalf("unknown lang fallback = (%q, %v)", got, ok)
	}

	// Unknown key returns false cleanly.
	if got, ok := Format("en", "noSuchKeyAnywhere", nil); ok || got != "" {
		t.Fatalf("unknown key = (%q, %v), want (\"\", false)", got, ok)
	}

	// Missing arg renders safe placeholder instead of crashing or empty string.
	got, ok = Format("en", "alertDiskSpaceLowBody", map[string]string{})
	if !ok || !strings.Contains(got, "?") {
		t.Fatalf("missing vars got (%q, %v)", got, ok)
	}

	// Missing or non-numeric plural var falls back to "other" safely.
	got, ok = Format("ro", "alertBtrfsMissingDeviceTitle", map[string]string{"count": "not-a-number"})
	if !ok || !strings.Contains(got, "not-a-number") {
		t.Fatalf("non-numeric plural got (%q, %v)", got, ok)
	}
}

func TestNormalizeLanguage(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		in   string
		want string
		ok   bool
	}{
		{"", "en", true},
		{"en", "en", true},
		{"EN-gb", "en", true},
		{"ro", "ro", true},
		{"ro-RO", "ro", true},
		{"de", "", false},
		{"en\r\nBcc: x", "", false},
	} {
		got, ok := Normalize(tc.in)
		if got != tc.want || ok != tc.ok {
			t.Errorf("Normalize(%q) = (%q, %v), want (%q, %v)", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}
