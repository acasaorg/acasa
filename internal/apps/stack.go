package apps

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
)

const (
	maxComposeFiles   = 8
	maxCustomFileSize = 128 << 10
	maxTotalStackSize = 256 << 10
	maxCustomServices = 32
	maxEnvEntries     = 256
	maxEnvLineLen     = 4096
)

var (
	// ErrInvalidEnv is returned when a .env file contains syntax errors or reserved keys.
	ErrInvalidEnv = errors.New("invalid .env file")
	// ErrInvalidComposeStack is returned when a custom or multi-file Compose stack is malformed.
	ErrInvalidComposeStack = errors.New("invalid compose stack")

	envKeyRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	composeNameRe  = regexp.MustCompile(`^compose(\.[a-z0-9][a-z0-9-]{0,31})?\.yaml$`)
	reservedEnvRes = regexp.MustCompile(`^(APP_DATA|APP_URL|ACASA_.*|COMPOSE_.*|DOCKER_.*|LD_.*|PATH|HOME|USER|SHELL|TMPDIR|SSL_.*|.*_PROXY)$`)
)

// ComposeFile is one Compose YAML layer in an app stack (for example
// compose.yaml plus compose.override.yaml).
type ComposeFile struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

// EnvEntry is one KEY=VALUE pair in an app's admin-managed .env file.
type EnvEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

// CapabilityWarning flags a security-relevant host capability requested by a
// Compose stack so an admin can review it before applying.
type CapabilityWarning struct {
	Service string `json:"service"`
	Kind    string `json:"kind"` // privileged, host_network, docker_socket, host_mount, published_port, cap_add, device
	Detail  string `json:"detail"`
}

// CapabilityReport summarizes the merged services, images, and host capability
// requests produced by layering one or more Compose files with .env values.
type CapabilityReport struct {
	Services []string            `json:"services"`
	Images   []string            `json:"images"`
	Warnings []CapabilityWarning `json:"warnings"`
}

// ValidateComposeFilename ensures a Compose layer filename stays strictly inside
// the app's .acasa directory with no path separators or traversal.
func ValidateComposeFilename(name string) error {
	if !composeNameRe.MatchString(name) {
		return fmt.Errorf("%w: invalid compose file name %q (must be compose.yaml or compose.<name>.yaml)", ErrInvalidComposeStack, name)
	}
	return nil
}

// IsReservedEnvKey reports whether key is owned by acasa or the container runtime.
func IsReservedEnvKey(key string) bool {
	return reservedEnvRes.MatchString(key)
}

// ParseEnv parses a .env file into ordered KEY=VALUE entries, rejecting reserved
// runtime variables and control characters.
func ParseEnv(text string) ([]EnvEntry, error) {
	if len(text) > maxCustomFileSize {
		return nil, fmt.Errorf("%w: .env exceeds %d bytes", ErrInvalidEnv, maxCustomFileSize)
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	seen := map[string]int{}
	entries := make([]EnvEntry, 0, len(lines))
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(raw) > maxEnvLineLen {
			return nil, fmt.Errorf("%w: line %d is too long", ErrInvalidEnv, i+1)
		}
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("%w: line %d missing '='", ErrInvalidEnv, i+1)
		}
		key = strings.TrimSpace(key)
		if !envKeyRe.MatchString(key) {
			return nil, fmt.Errorf("%w: line %d invalid key %q", ErrInvalidEnv, i+1, key)
		}
		if IsReservedEnvKey(key) {
			return nil, fmt.Errorf("%w: key %q is reserved by acasa", ErrInvalidEnv, key)
		}
		val = unquoteEnvValue(strings.TrimSpace(val))
		for _, r := range val {
			if unicode.IsControl(r) && r != '\t' {
				return nil, fmt.Errorf("%w: key %q contains control characters", ErrInvalidEnv, key)
			}
		}
		if idx, exists := seen[key]; exists {
			entries[idx].Value = val
			continue
		}
		if len(entries) >= maxEnvEntries {
			return nil, fmt.Errorf("%w: too many entries (max %d)", ErrInvalidEnv, maxEnvEntries)
		}
		seen[key] = len(entries)
		entries = append(entries, EnvEntry{Key: key, Value: val})
	}
	return entries, nil
}

// FormatEnv serializes ordered KEY=VALUE entries into a clean .env file.
func FormatEnv(entries []EnvEntry) string {
	var b strings.Builder
	for _, e := range entries {
		b.WriteString(e.Key)
		b.WriteByte('=')
		if needsEnvQuotes(e.Value) {
			b.WriteByte('"')
			escaped := strings.ReplaceAll(e.Value, `\`, `\\`)
			escaped = strings.ReplaceAll(escaped, `"`, `\"`)
			b.WriteString(escaped)
			b.WriteByte('"')
		} else {
			b.WriteString(e.Value)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// EnvMap turns ordered entries into a lookup map.
func EnvMap(entries []EnvEntry) map[string]string {
	out := make(map[string]string, len(entries))
	for _, e := range entries {
		out[e.Key] = e.Value
	}
	return out
}

func unquoteEnvValue(v string) string {
	if len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"' {
		inner := v[1 : len(v)-1]
		inner = strings.ReplaceAll(inner, `\"`, `"`)
		inner = strings.ReplaceAll(inner, `\\`, `\`)
		return inner
	}
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	return v
}

func needsEnvQuotes(v string) bool {
	return strings.ContainsAny(v, " \t#\"'\\$")
}

// InspectCustomCompose merges one or more Compose YAML layers (such as
// compose.yaml + compose.override.yaml) with env values via compose-go and
// returns a CapabilityReport summarizing services, images, and host capability
// requests for admin review.
func InspectCustomCompose(ctx context.Context, appIDVal string, files []ComposeFile, env map[string]string) (CapabilityReport, error) {
	if len(appIDVal) > 63 || !appID.MatchString(appIDVal) {
		return CapabilityReport{}, fmt.Errorf("%w: invalid app id %q", ErrInvalidComposeStack, appIDVal)
	}
	if len(files) == 0 || len(files) > maxComposeFiles {
		return CapabilityReport{}, fmt.Errorf("%w: expected 1..%d compose files", ErrInvalidComposeStack, maxComposeFiles)
	}

	seenNames := map[string]bool{}
	totalBytes := 0
	configFiles := make([]types.ConfigFile, 0, len(files))
	for _, f := range files {
		if err := ValidateComposeFilename(f.Name); err != nil {
			return CapabilityReport{}, err
		}
		if seenNames[f.Name] {
			return CapabilityReport{}, fmt.Errorf("%w: duplicate compose file %q", ErrInvalidComposeStack, f.Name)
		}
		seenNames[f.Name] = true
		if len(f.Content) == 0 || len(f.Content) > maxCustomFileSize {
			return CapabilityReport{}, fmt.Errorf("%w: compose file %q has invalid size", ErrInvalidComposeStack, f.Name)
		}
		totalBytes += len(f.Content)
		if totalBytes > maxTotalStackSize {
			return CapabilityReport{}, fmt.Errorf("%w: combined compose stack exceeds %d bytes", ErrInvalidComposeStack, maxTotalStackSize)
		}
		configFiles = append(configFiles, types.ConfigFile{
			Filename: f.Name,
			Content:  []byte(f.Content),
		})
	}
	if !seenNames["compose.yaml"] {
		return CapabilityReport{}, fmt.Errorf("%w: base compose.yaml is required", ErrInvalidComposeStack)
	}

	envValues := map[string]string{
		"APP_DATA": "/var/lib/acasa/apps/" + appIDVal,
		"APP_URL":  "http://acasa.local",
	}
	for k, v := range env {
		if !IsReservedEnvKey(k) {
			envValues[k] = v
		}
	}

	project, err := loader.LoadWithContext(ctx, types.ConfigDetails{
		WorkingDir:  "/var/lib/acasa/apps/" + appIDVal,
		ConfigFiles: configFiles,
		Environment: types.Mapping(envValues),
	}, func(o *loader.Options) {
		o.SetProjectName("acasa-"+appIDVal, true)
		o.SkipResolveEnvironment = false
		o.SkipNormalization = false
		o.SkipConsistencyCheck = false
	})
	if err != nil {
		return CapabilityReport{}, fmt.Errorf("%w: %w", ErrInvalidComposeStack, err)
	}
	if len(project.Services) == 0 {
		return CapabilityReport{}, fmt.Errorf("%w: compose stack defines no services", ErrInvalidComposeStack)
	}
	if len(project.Services) > maxCustomServices {
		return CapabilityReport{}, fmt.Errorf("%w: too many services (%d > %d)", ErrInvalidComposeStack, len(project.Services), maxCustomServices)
	}

	appPrefix := "/var/lib/acasa/apps/" + appIDVal + "/"
	report := CapabilityReport{
		Services: make([]string, 0, len(project.Services)),
		Images:   make([]string, 0, len(project.Services)),
		Warnings: []CapabilityWarning{},
	}

	names := make([]string, 0, len(project.Services))
	for name := range project.Services {
		names = append(names, name)
	}
	slices.Sort(names)

	for _, name := range names {
		svc := project.Services[name]
		report.Services = append(report.Services, name)
		if svc.Image != "" {
			report.Images = append(report.Images, svc.Image)
		}
		if svc.Privileged {
			report.Warnings = append(report.Warnings, CapabilityWarning{
				Service: name, Kind: "privileged", Detail: "Container requests full privileged host access",
			})
		}
		if svc.NetworkMode == "host" {
			report.Warnings = append(report.Warnings, CapabilityWarning{
				Service: name, Kind: "host_network", Detail: "Container shares the server's host network stack",
			})
		}
		for _, capName := range svc.CapAdd {
			report.Warnings = append(report.Warnings, CapabilityWarning{
				Service: name, Kind: "cap_add", Detail: "Adds Linux capability " + capName,
			})
		}
		for _, dev := range svc.Devices {
			report.Warnings = append(report.Warnings, CapabilityWarning{
				Service: name, Kind: "device", Detail: "Passes host device " + dev.Source,
			})
		}
		for _, p := range svc.Ports {
			report.Warnings = append(report.Warnings, CapabilityWarning{
				Service: name, Kind: "published_port", Detail: fmt.Sprintf("Publishes port %s -> %d/%s", p.Published, p.Target, p.Protocol),
			})
		}
		for _, v := range svc.Volumes {
			if v.Source == "/var/run/docker.sock" {
				report.Warnings = append(report.Warnings, CapabilityWarning{
					Service: name, Kind: "docker_socket", Detail: "Mounts /var/run/docker.sock (equivalent to root)",
				})
				continue
			}
			if v.Type == types.VolumeTypeBind && v.Source != "" && !strings.HasPrefix(v.Source, appPrefix) {
				report.Warnings = append(report.Warnings, CapabilityWarning{
					Service: name, Kind: "host_mount", Detail: fmt.Sprintf("Mounts host path %s to %s", v.Source, v.Target),
				})
			}
		}
	}
	return report, nil
}
