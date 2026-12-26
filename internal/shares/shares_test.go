package shares

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateShare(t *testing.T) {
	t.Parallel()

	valid := Share{
		Name:             "Family Photos",
		Path:             "/srv/acasa/photos",
		Comment:          "Shared household photos",
		ValidUsers:       []string{"ana", "ion"},
		ValidGroups:      []string{"family"},
		TimeMachine:      true,
		TimeMachineMaxMB: 512000,
	}
	if err := ValidateShare(valid); err != nil {
		t.Fatalf("valid share rejected: %v", err)
	}

	cases := []struct {
		name  string
		share Share
	}{
		{"empty name", Share{Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"dot name", Share{Name: ".", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"dotdot name", Share{Name: "..", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"leading space", Share{Name: " photos", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"bracket injection", Share{Name: "a]\n[evil", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"avahi comma injection", Share{Name: "Mac,adVF=0x83", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"avahi equals injection", Share{Name: "Mac=Backup", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"windows illegal char", Share{Name: "Photos:2026", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"reserved global", Share{Name: "GLOBAL", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"reserved admin$", Share{Name: "ADMIN$", Path: "/srv/a", ValidUsers: []string{"ana"}}},
		{"relative path", Share{Name: "docs", Path: "srv/docs", ValidUsers: []string{"ana"}}},
		{"unclean path", Share{Name: "docs", Path: "/srv/../etc", ValidUsers: []string{"ana"}}},
		{"trailing space in path", Share{Name: "docs", Path: "/srv/share ", ValidUsers: []string{"ana"}}},
		{"backslash continuation in path", Share{Name: "docs", Path: `/srv/share\`, ValidUsers: []string{"ana"}}},
		{"percent macro in path", Share{Name: "docs", Path: "/srv/%m", ValidUsers: []string{"ana"}}},
		{"backslash continuation in comment", Share{Name: "docs", Path: "/srv/a", Comment: `Photos \`, ValidUsers: []string{"ana"}}},
		{"percent macro in comment", Share{Name: "docs", Path: "/srv/a", Comment: "Hello %U", ValidUsers: []string{"ana"}}},
		{"invalid utf8 in comment", Share{Name: "docs", Path: "/srv/a", Comment: string([]byte{0xff}), ValidUsers: []string{"ana"}}},
		{"no users or groups", Share{Name: "docs", Path: "/srv/a"}},
		{"invalid user injection", Share{Name: "docs", Path: "/srv/a", ValidUsers: []string{"ana\nguest ok = yes"}}},
		{"invalid group", Share{Name: "docs", Path: "/srv/a", ValidGroups: []string{"@family"}}},
		{"read-only time machine", Share{Name: "tm", Path: "/srv/tm", ValidUsers: []string{"ana"}, ReadOnly: true, TimeMachine: true}},
		{"quota without time machine", Share{Name: "tm", Path: "/srv/tm", ValidUsers: []string{"ana"}, TimeMachineMaxMB: 100}},
		{"negative quota", Share{Name: "tm", Path: "/srv/tm", ValidUsers: []string{"ana"}, TimeMachine: true, TimeMachineMaxMB: -1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := ValidateShare(tc.share); err == nil {
				t.Errorf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

func TestRenderSambaConfigAndDuplicateNames(t *testing.T) {
	t.Parallel()

	_, err := RenderSambaConfig([]Share{
		{Name: "Photos", Path: "/srv/a", ValidUsers: []string{"ana"}},
		{Name: "photos", Path: "/srv/b", ValidUsers: []string{"ion"}},
	})
	if err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("expected duplicate error, got %v", err)
	}

	got, err := RenderSambaConfig([]Share{
		{
			Name:             "TimeMachine",
			Path:             "/srv/tm",
			ValidUsers:       []string{"ion", "ana", "ana"},
			ValidGroups:      []string{"family", "family"},
			TimeMachine:      true,
			TimeMachineMaxMB: 1024000,
		},
		{
			Name:        "Archive",
			Path:        "/srv/archive",
			Comment:     "Read-only family archive",
			ValidGroups: []string{"family"},
			ReadOnly:    true,
		},
	})
	if err != nil {
		t.Fatalf("RenderSambaConfig: %v", err)
	}
	if strings.Index(got, "[Archive]") > strings.Index(got, "[TimeMachine]") {
		t.Errorf("shares not sorted deterministically:\n%s", got)
	}
	for _, want := range []string{
		"guest ok = no",
		"hide unreadable = yes",
		"access based share enum = yes",
		"valid users = @family ana ion",
		"read only = yes",
		"read only = no",
		"create mask = 0660",
		"vfs objects = fruit streams_xattr",
		"fruit:time machine = yes",
		"fruit:time machine max size = 1024000M",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("rendered config missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "fruit:aapl") {
		t.Errorf("global fruit:aapl directive must not be emitted in per-share config:\n%s", got)
	}
}

func TestRenderAvahiServiceXML(t *testing.T) {
	t.Parallel()

	// Default server name uses %h with replace-wildcards="yes"; no Time Machine omits _adisk._tcp.
	noTM, err := RenderAvahiService("", []Share{{Name: "Docs", Path: "/srv/docs", ValidUsers: []string{"ana"}}})
	if err != nil {
		t.Fatalf("RenderAvahiService default: %v", err)
	}
	var p1 avahiServiceGroup
	if err := xml.Unmarshal([]byte(noTM), &p1); err != nil {
		t.Fatalf("invalid XML: %v", err)
	}
	if p1.Name.Value != "%h" || p1.Name.ReplaceWildcards != "yes" || len(p1.Services) != 2 {
		t.Errorf("unexpected default Avahi service: %+v", p1)
	}

	// Custom server name sets replace-wildcards="no" and escapes XML; multiple Time Machine shares get dk0/dk1.
	withTM, err := RenderAvahiService("Home & NAS", []Share{
		{Name: "Mac Backup B", Path: "/srv/tmb", ValidUsers: []string{"ana"}, TimeMachine: true},
		{Name: "Mac Backup A", Path: "/srv/tma", ValidUsers: []string{"ana"}, TimeMachine: true},
	})
	if err != nil {
		t.Fatalf("RenderAvahiService with TM: %v", err)
	}
	var p2 avahiServiceGroup
	if err := xml.Unmarshal([]byte(withTM), &p2); err != nil {
		t.Fatalf("invalid XML: %v", err)
	}
	if p2.Name.Value != "Home & NAS" || p2.Name.ReplaceWildcards != "no" || len(p2.Services) != 3 {
		t.Fatalf("unexpected custom Avahi service: %+v", p2)
	}
	adisk := p2.Services[2]
	if adisk.Type != "_adisk._tcp" || len(adisk.TxtRecords) != 3 ||
		adisk.TxtRecords[1] != "dk0=adVN=Mac Backup A,adVF=0x82" ||
		adisk.TxtRecords[2] != "dk1=adVN=Mac Backup B,adVF=0x82" {
		t.Errorf("unexpected _adisk records: %+v", adisk)
	}

	// Oversized or control-char server names rejected.
	if _, err := RenderAvahiService(strings.Repeat("a", 64), nil); err == nil {
		t.Error("expected >63-byte server name error")
	}
	if _, err := RenderAvahiService("bad\x07name", nil); err == nil {
		t.Error("expected control-char server name error")
	}
}

func TestPreservesExistingUserSmbConfPermissionsCRLFAndRefusesSymlinks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	smbConf := filepath.Join(dir, "etc/samba/smb.conf")
	includePath := filepath.Join(dir, "etc/samba/acasa.conf")
	avahiPath := filepath.Join(dir, "etc/avahi/services/acasa-smb.service")

	// User smb.conf with CRLF line endings, custom 0640 mode, and commented include line.
	userOriginal := strings.Join([]string{
		"# My custom Samba config",
		"[global]",
		"    workgroup = HOMEGROUP",
		"    # include = " + includePath,
		"",
		"[custom-user-share]",
		"    path = /mnt/manual",
		"    read only = yes",
		"",
	}, "\r\n")
	if err := os.MkdirAll(filepath.Dir(smbConf), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(smbConf, []byte(userOriginal), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(smbConf, 0o640); err != nil {
		t.Fatal(err)
	}

	cfg := Config{SmbConfPath: smbConf, IncludePath: includePath, AvahiServicePath: avahiPath}
	list := []Share{{Name: "Family", Path: "/srv/family", ValidGroups: []string{"family"}}}

	// Validation failure (bad ServerName) must NOT touch disk before failing.
	badCfg := cfg
	badCfg.ServerName = strings.Repeat("x", 64)
	if err := Sync(badCfg, list); err == nil {
		t.Fatal("expected Sync to fail on invalid ServerName")
	}
	if _, err := os.Stat(includePath); !os.IsNotExist(err) {
		t.Fatalf("failed Sync should not have written %s", includePath)
	}

	// Real Sync + idempotent second Sync.
	if err := Sync(cfg, list); err != nil {
		t.Fatalf("Sync: %v", err)
	}
	if err := Sync(cfg, list); err != nil {
		t.Fatalf("second Sync: %v", err)
	}

	st, err := os.Stat(smbConf)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o640 {
		t.Errorf("smb.conf permissions changed to %#o, want 0640", st.Mode().Perm())
	}
	afterSync, err := os.ReadFile(smbConf)
	if err != nil {
		t.Fatal(err)
	}
	// Must have a clean Samba directive with NO inline # comment!
	if !strings.Contains(string(afterSync), "include = "+includePath+"\r\n") {
		t.Fatalf("expected clean CRLF include directive without inline comment:\n%q", afterSync)
	}

	// Empty share list removes Avahi service file cleanly.
	if err := Sync(cfg, nil); err != nil {
		t.Fatalf("Sync empty: %v", err)
	}
	if _, err := os.Stat(avahiPath); !os.IsNotExist(err) {
		t.Errorf("empty share list should remove Avahi service: %v", err)
	}

	// Remove restores the exact original CRLF bytes.
	if err := Remove(cfg); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	afterRemove, err := os.ReadFile(smbConf)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterRemove) != userOriginal {
		t.Errorf("smb.conf after Remove differs:\ngot:  %q\nwant: %q", afterRemove, userOriginal)
	}

	// Symlinked smb.conf is refused rather than destroyed.
	target := filepath.Join(dir, "real-smb.conf")
	if err := os.WriteFile(target, []byte("[global]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sym := filepath.Join(dir, "sym-smb.conf")
	if err := os.Symlink(target, sym); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureIncludeLine(sym, includePath); err == nil {
		t.Error("expected symlinked smb.conf to be refused")
	}
}
