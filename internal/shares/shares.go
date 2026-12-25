// Package shares generates acasa's managed Samba include file and Avahi
// discovery service XML without rewriting the user's own smb.conf.
// docs/architecture/shares.md explains the rules.
package shares

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	// DefaultSmbConfPath is the system Samba configuration file.
	DefaultSmbConfPath = "/etc/samba/smb.conf"
	// DefaultIncludePath is acasa's generated Samba include file.
	DefaultIncludePath = "/etc/samba/acasa.conf"
	// DefaultAvahiServicePath is acasa's Avahi SMB + Time Machine service file.
	DefaultAvahiServicePath = "/etc/avahi/services/acasa-smb.service"

	managedComment = "# Managed by acasa — do not edit by hand."
	includeComment = "# acasa managed shares"
)

// Share describes one SMB folder share managed by acasa.
type Share struct {
	Name             string
	Path             string
	Comment          string
	ValidUsers       []string // Linux user names
	ValidGroups      []string // Linux group names (rendered with @ prefix)
	ReadOnly         bool
	TimeMachine      bool
	TimeMachineMaxMB int64 // optional quota in MiB when TimeMachine is true (0 = unlimited)
}

// Config locates the Samba and Avahi files managed by acasa. Callers must
// serialize concurrent Sync/Remove operations on the same Config.
type Config struct {
	SmbConfPath      string
	IncludePath      string
	AvahiServicePath string
	ServerName       string // optional display name for Avahi (empty uses "%h" wildcard)
}

func (c Config) withDefaults() Config {
	if c.SmbConfPath == "" {
		c.SmbConfPath = DefaultSmbConfPath
	}
	if c.IncludePath == "" {
		c.IncludePath = DefaultIncludePath
	}
	if c.AvahiServicePath == "" {
		c.AvahiServicePath = DefaultAvahiServicePath
	}
	return c
}

var (
	// Strict Linux user/group name matching useradd/systemd-sysusers rules.
	principalRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	// Reject Samba section/comment/macro chars, Avahi _adisk TXT separators (,=),
	// and Windows/SMB-illegal characters (<>:"|?*\/).
	forbiddenShareChars = `[]/\%;#,=<>:"|?*` + "\r\n\t\x00"
	reservedShareNames  = []string{"global", "homes", "printers", "print$", "ipc$", "admin$"}
)

func hasControlOrInvalidUTF8(s string) bool {
	if !utf8.ValidString(s) {
		return true
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ValidateShare verifies that s is safe to render into Samba and Avahi config
// files and enforces the rule that every share restricts access explicitly.
func ValidateShare(s Share) error {
	name := strings.TrimSpace(s.Name)
	if name == "" || name != s.Name || name == "." || name == ".." {
		return errors.New("share name must be non-empty, not '.' or '..', without leading or trailing spaces")
	}
	if len(name) > 80 {
		return fmt.Errorf("share name %q exceeds 80 bytes", name)
	}
	if strings.ContainsAny(name, forbiddenShareChars) || hasControlOrInvalidUTF8(name) {
		return fmt.Errorf("share name %q contains forbidden characters", name)
	}
	if slices.Contains(reservedShareNames, strings.ToLower(name)) {
		return fmt.Errorf("share name %q is reserved by Samba", name)
	}

	if s.Path == "" || strings.TrimSpace(s.Path) != s.Path || !filepath.IsAbs(s.Path) || filepath.Clean(s.Path) != s.Path {
		return fmt.Errorf("share %q path %q must be a clean absolute path without surrounding whitespace", name, s.Path)
	}
	// Reject Samba line-continuation (\), macro expansion (%), and control characters.
	if strings.ContainsAny(s.Path, `\%`) || hasControlOrInvalidUTF8(s.Path) {
		return fmt.Errorf("share %q path contains forbidden Samba characters", name)
	}
	if strings.ContainsAny(s.Comment, `\%`) || hasControlOrInvalidUTF8(s.Comment) {
		return fmt.Errorf("share %q comment contains forbidden Samba characters", name)
	}

	// Rule: a share never shows a folder to somebody who can't read it.
	if len(s.ValidUsers) == 0 && len(s.ValidGroups) == 0 {
		return fmt.Errorf("share %q must grant access to at least one user or group", name)
	}
	for _, u := range s.ValidUsers {
		if !principalRe.MatchString(u) {
			return fmt.Errorf("share %q has invalid user name %q", name, u)
		}
	}
	for _, g := range s.ValidGroups {
		if !principalRe.MatchString(g) {
			return fmt.Errorf("share %q has invalid group name %q", name, g)
		}
	}
	if s.TimeMachine && s.ReadOnly {
		return fmt.Errorf("share %q cannot enable Time Machine on a read-only share", name)
	}
	if s.TimeMachineMaxMB < 0 {
		return fmt.Errorf("share %q has negative Time Machine quota", name)
	}
	if s.TimeMachineMaxMB > 0 && !s.TimeMachine {
		return fmt.Errorf("share %q sets Time Machine quota without enabling Time Machine", name)
	}
	return nil
}

func validateIncludePath(p string) error {
	if p == "" || strings.TrimSpace(p) != p || !filepath.IsAbs(p) || filepath.Clean(p) != p {
		return fmt.Errorf("invalid include path %q", p)
	}
	if strings.ContainsAny(p, `\%#;`) || hasControlOrInvalidUTF8(p) {
		return fmt.Errorf("include path %q contains forbidden characters", p)
	}
	return nil
}

// RenderSambaConfig renders acasa's managed Samba include file for shares.
// Shares are sorted by name for deterministic output.
func RenderSambaConfig(list []Share) (string, error) {
	sorted, err := validateAndSort(list)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	b.WriteString(managedComment + "\n")
	for _, s := range sorted {
		principals := formatPrincipals(s.ValidUsers, s.ValidGroups)
		b.WriteByte('\n')
		fmt.Fprintf(&b, "[%s]\n", s.Name)
		if s.Comment != "" {
			fmt.Fprintf(&b, "    comment = %s\n", s.Comment)
		}
		fmt.Fprintf(&b, "    path = %s\n", s.Path)
		b.WriteString("    browseable = yes\n")
		b.WriteString("    guest ok = no\n")
		b.WriteString("    hide unreadable = yes\n")
		b.WriteString("    access based share enum = yes\n")
		fmt.Fprintf(&b, "    valid users = %s\n", principals)
		if s.ReadOnly {
			b.WriteString("    read only = yes\n")
		} else {
			b.WriteString("    read only = no\n")
			b.WriteString("    create mask = 0660\n")
			b.WriteString("    directory mask = 0770\n")
		}
		if s.TimeMachine {
			// Per-share vfs_fruit Time Machine directives (fruit:aapl is a global setting).
			b.WriteString("    vfs objects = fruit streams_xattr\n")
			b.WriteString("    fruit:time machine = yes\n")
			if s.TimeMachineMaxMB > 0 {
				fmt.Fprintf(&b, "    fruit:time machine max size = %dM\n", s.TimeMachineMaxMB)
			}
		}
	}
	return b.String(), nil
}

type avahiServiceGroup struct {
	XMLName  xml.Name       `xml:"service-group"`
	Name     avahiName      `xml:"name"`
	Services []avahiService `xml:"service"`
}

type avahiName struct {
	ReplaceWildcards string `xml:"replace-wildcards,attr"`
	Value            string `xml:",chardata"`
}

type avahiService struct {
	Type       string   `xml:"type"`
	Port       int      `xml:"port"`
	TxtRecords []string `xml:"txt-record,omitempty"`
}

// RenderAvahiService renders an Avahi service XML file advertising SMB and
// (when any share enables Time Machine) Apple Time Machine discovery (_adisk._tcp).
func RenderAvahiService(serverName string, list []Share) (string, error) {
	sorted, err := validateAndSort(list)
	if err != nil {
		return "", err
	}
	replaceWildcards := "no"
	if serverName == "" {
		serverName = "%h"
		replaceWildcards = "yes"
	} else {
		if strings.TrimSpace(serverName) != serverName || hasControlOrInvalidUTF8(serverName) {
			return "", errors.New("server name contains invalid characters or surrounding whitespace")
		}
		if len(serverName) > 63 {
			return "", errors.New("server name exceeds 63 UTF-8 bytes (DNS-SD limit)")
		}
	}

	group := avahiServiceGroup{
		Name: avahiName{ReplaceWildcards: replaceWildcards, Value: serverName},
		Services: []avahiService{
			{Type: "_smb._tcp", Port: 445},
			{Type: "_device-info._tcp", Port: 0, TxtRecords: []string{"model=RackMac"}},
		},
	}

	var tmRecords []string
	dkIdx := 0
	for _, s := range sorted {
		if !s.TimeMachine {
			continue
		}
		if dkIdx == 0 {
			tmRecords = append(tmRecords, "sys=waMa=0,adVF=0x100")
		}
		tmRecords = append(tmRecords, fmt.Sprintf("dk%d=adVN=%s,adVF=0x82", dkIdx, s.Name))
		dkIdx++
	}
	if len(tmRecords) > 0 {
		group.Services = append(group.Services, avahiService{
			Type:       "_adisk._tcp",
			Port:       9,
			TxtRecords: tmRecords,
		})
	}

	body, err := xml.MarshalIndent(group, "", "  ")
	if err != nil {
		return "", err
	}
	return xml.Header + "<!DOCTYPE service-group SYSTEM \"avahi-service.dtd\">\n" + string(body) + "\n", nil
}

// EnsureIncludeLine appends acasa's managed include directive at the end of
// smbConfPath without rewriting user settings, destroying symlinks, or
// loosening existing file permissions. Because acasa.conf defines [Share]
// sections, placing the include at the end avoids leaking section state into
// [global].
func EnsureIncludeLine(smbConfPath, includePath string) (changed bool, err error) {
	if err := validateIncludePath(includePath); err != nil {
		return false, err
	}
	raw, mode, err := readExistingRegular(smbConfPath, 0o644)
	if err != nil {
		return false, err
	}
	updated, changed := appendIncludeBlock(string(raw), includePath)
	if !changed {
		return false, nil
	}
	return true, writeFileAtomic(smbConfPath, []byte(updated), mode)
}

// RemoveIncludeLine removes only acasa's managed include block from
// smbConfPath, leaving all user-authored Samba settings, line endings, and
// permissions intact.
func RemoveIncludeLine(smbConfPath, includePath string) (changed bool, err error) {
	if err := validateIncludePath(includePath); err != nil {
		return false, err
	}
	raw, mode, err := readExistingRegular(smbConfPath, 0o644)
	if err != nil {
		return false, err
	}
	if len(raw) == 0 {
		return false, nil
	}
	updated, changed := removeIncludeBlock(string(raw), includePath)
	if !changed {
		return false, nil
	}
	return true, writeFileAtomic(smbConfPath, []byte(updated), mode)
}

// Sync validates and renders all outputs before writing any file, then writes
// acasa's managed Samba include file, ensures the single include line exists in
// smb.conf, and writes (or removes, when shares is empty) the Avahi service file.
func Sync(cfg Config, list []Share) error {
	cfg = cfg.withDefaults()
	if err := validateIncludePath(cfg.IncludePath); err != nil {
		return err
	}
	if err := validateDistinctPaths(cfg.SmbConfPath, cfg.IncludePath, cfg.AvahiServicePath); err != nil {
		return err
	}

	// Render everything before mutating disk so validation errors leave no partial state.
	sambaConf, err := RenderSambaConfig(list)
	if err != nil {
		return err
	}
	var avahiXML string
	if len(list) > 0 {
		avahiXML, err = RenderAvahiService(cfg.ServerName, list)
		if err != nil {
			return err
		}
	}

	if err := refuseSymlink(cfg.IncludePath); err != nil {
		return err
	}
	if err := refuseSymlink(cfg.AvahiServicePath); err != nil {
		return err
	}
	if err := writeFileAtomic(cfg.IncludePath, []byte(sambaConf), 0o644); err != nil {
		return err
	}
	if _, err := EnsureIncludeLine(cfg.SmbConfPath, cfg.IncludePath); err != nil {
		return err
	}
	if len(list) == 0 {
		return removeIfExists(cfg.AvahiServicePath)
	}
	return writeFileAtomic(cfg.AvahiServicePath, []byte(avahiXML), 0o644)
}

// Remove deletes acasa's managed include file, Avahi service file, and its
// include directive from smb.conf, leaving the user's own Samba setup intact.
func Remove(cfg Config) error {
	cfg = cfg.withDefaults()
	if err := validateIncludePath(cfg.IncludePath); err != nil {
		return err
	}
	if err := validateDistinctPaths(cfg.SmbConfPath, cfg.IncludePath, cfg.AvahiServicePath); err != nil {
		return err
	}
	if _, err := RemoveIncludeLine(cfg.SmbConfPath, cfg.IncludePath); err != nil {
		return err
	}
	if err := refuseSymlink(cfg.IncludePath); err != nil {
		return err
	}
	if err := refuseSymlink(cfg.AvahiServicePath); err != nil {
		return err
	}
	if err := removeIfExists(cfg.IncludePath); err != nil {
		return err
	}
	return removeIfExists(cfg.AvahiServicePath)
}

func validateDistinctPaths(smbConf, includePath, avahiPath string) error {
	paths := []string{filepath.Clean(smbConf), filepath.Clean(includePath), filepath.Clean(avahiPath)}
	for i := range paths {
		for j := i + 1; j < len(paths); j++ {
			if paths[i] == paths[j] {
				return fmt.Errorf("managed paths must be distinct: %s", paths[i])
			}
		}
	}
	return nil
}

func validateAndSort(list []Share) ([]Share, error) {
	seen := make(map[string]bool, len(list))
	out := make([]Share, len(list))
	for i, s := range list {
		if err := ValidateShare(s); err != nil {
			return nil, err
		}
		key := strings.ToLower(s.Name)
		if seen[key] {
			return nil, fmt.Errorf("duplicate share name %q (case-insensitive)", s.Name)
		}
		seen[key] = true
		out[i] = s
	}
	slices.SortFunc(out, func(a, b Share) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out, nil
}

func formatPrincipals(users, groups []string) string {
	all := make([]string, 0, len(users)+len(groups))
	all = append(all, users...)
	for _, g := range groups {
		all = append(all, "@"+g)
	}
	slices.Sort(all)
	all = slices.Compact(all)
	return strings.Join(all, " ")
}

func isIncludeLineFor(line, includePath string) bool {
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
		return false
	}
	k, v, ok := strings.Cut(trimmed, "=")
	if !ok || !strings.EqualFold(strings.TrimSpace(k), "include") {
		return false
	}
	return strings.TrimSpace(v) == includePath
}

func detectEOL(content string) string {
	if strings.Contains(content, "\r\n") {
		return "\r\n"
	}
	return "\n"
}

func appendIncludeBlock(content, includePath string) (string, bool) {
	eol := detectEOL(content)
	for line := range strings.SplitSeq(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if isIncludeLineFor(line, includePath) {
			return content, false
		}
	}

	// Put the marker on its own preceding comment line: Samba does not support
	// inline # comments on directive values.
	block := includeComment + eol + "include = " + includePath + eol
	if content == "" {
		return block, true
	}
	// If the file ends with an open line-continuation or lacks a newline, close it first.
	prefix := content
	if !strings.HasSuffix(prefix, "\n") {
		prefix += eol
	}
	if strings.HasSuffix(strings.TrimRight(prefix, "\r\n"), `\`) {
		prefix += eol
	}
	return prefix + block, true
}

func removeIncludeBlock(content, includePath string) (string, bool) {
	eol := detectEOL(content)
	hadTrailingNL := strings.HasSuffix(content, "\n")
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	if hadTrailingNL {
		norm = strings.TrimSuffix(norm, "\n")
	}
	lines := strings.Split(norm, "\n")

	out := make([]string, 0, len(lines))
	changed := false
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == includeComment && i+1 < len(lines) && isIncludeLineFor(lines[i+1], includePath) {
			changed = true
			i++
			continue
		}
		if isIncludeLineFor(lines[i], includePath) {
			changed = true
			continue
		}
		out = append(out, lines[i])
	}
	if !changed {
		return content, false
	}
	if len(out) == 0 {
		return "", true
	}
	joined := strings.Join(out, eol)
	if hadTrailingNL {
		joined += eol
	}
	return joined, true
}

func refuseSymlink(path string) error {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func readExistingRegular(path string, defaultMode fs.FileMode) ([]byte, fs.FileMode, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, defaultMode, nil
		}
		return nil, 0, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file (refusing to overwrite symlink or special file)", path)
	}
	data, err := os.ReadFile(path) //nolint:gosec // managed Samba config path verified regular above
	if err != nil {
		return nil, 0, err
	}
	return data, st.Mode().Perm(), nil
}

func writeFileAtomic(path string, data []byte, mode fs.FileMode) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // system Samba/Avahi config folders must be readable by daemons
		return err
	}
	f, err := os.CreateTemp(dir, ".acasa-share-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	renamed := false
	defer func() {
		if err != nil && !renamed {
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil { //nolint:forbidigo // atomically updating managed Samba/Avahi config file
		return err
	}
	renamed = true
	return syncDir(dir)
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func syncDir(dir string) error {
	d, err := os.Open(dir) //nolint:gosec // managed config directory
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
