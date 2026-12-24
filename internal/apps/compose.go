// Package apps validates and resolves curated Docker Compose files through
// compose-go, parses Compose JSON progress output, and coordinates quiesced
// app updates with immutable rollback points and crash recovery.
// docs/architecture/apps.md, docs/architecture/app-updates.md, and
// docs/design/2026-12-24-one-binary-and-compose.md explain the rules.
package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/compose-spec/compose-go/v2/cli"
	"github.com/compose-spec/compose-go/v2/loader"
	"github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v4"
)

// Sentinel errors returned by Compose policy validation and updates.
var (
	ErrInvalidAppID      = errors.New("invalid app id")
	ErrDisallowedField   = errors.New("compose file contains disallowed field or YAML construct")
	ErrMultiDocYAML      = errors.New("compose file must contain a single YAML document")
	ErrMissingSetting    = errors.New("compose file references undeclared or missing setting")
	ErrUnsafeVolume      = errors.New("compose file contains disallowed volume, bind mount, tmpfs, or network")
	ErrUnsafePrivilege   = errors.New("compose file requests privileged mode or host networking without signed per-service exception")
	ErrRoundTripChanged  = errors.New("resolved compose file changed meaning on reload")
	ErrVersionBlocked    = errors.New("app version is marked bad and cannot be installed")
	ErrNoRollbackMethod  = errors.New("no rollback method available for automatic update")
	ErrInsufficientSpace = errors.New("not enough free space for safe update and rollback")
	ErrUpdateJournalOpen = errors.New("another app update is already in progress or incomplete")
)

const (
	maxComposeYAMLBytes = 1 << 20   // 1 MiB
	maxShmSizeBytes     = 512 << 20 // 512 MiB cap on /dev/shm
	maxTmpfsSizeBytes   = 256 << 20 // 256 MiB cap per tmpfs mount
	maxProgressLayers   = 4096
)

var (
	appIDRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	imageRefRe  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/:@-]{0,255}$`)
	standardTag = map[string]bool{
		"": true, "!!map": true, "!!seq": true, "!!str": true,
		"!!int": true, "!!float": true, "!!bool": true, "!!null": true,
	}
)

// baseAllowedFields is the fixed root-boundary allowlist of Compose fields
// established by Spike 1 (docs/design/2026-12-24-one-binary-and-compose.md).
// Everything not on this list is refused in BOTH original and resolved YAML.
var baseAllowedFields = strings.Fields(`
name services services.* networks networks.* networks.*.name networks.*.internal
volumes volumes.* volumes.*.name
services.*.image services.*.command services.*.entrypoint services.*.environment services.*.environment.*
services.*.labels services.*.labels.* services.*.depends_on services.*.depends_on.* services.*.depends_on.*.condition
services.*.depends_on.*.required services.*.healthcheck services.*.healthcheck.test services.*.healthcheck.interval
services.*.healthcheck.timeout services.*.healthcheck.retries services.*.healthcheck.start_period
services.*.networks services.*.networks.* services.*.volumes services.*.volumes.type services.*.volumes.source
services.*.volumes.target services.*.volumes.read_only services.*.volumes.volume services.*.volumes.bind
services.*.volumes.bind.create_host_path services.*.restart services.*.user services.*.read_only services.*.tmpfs
services.*.shm_size services.*.stop_grace_period services.*.init services.*.working_dir`)

// AllowedMediaDir grants an app access to one host media folder.
type AllowedMediaDir struct {
	Path     string
	ReadOnly bool
}

// ResolveOptions configures how ResolveAndVerify validates and interpolates a
// catalogue app's Compose file. Privileged and host-network exceptions are
// scoped per service name (docs/architecture/root-boundary.md).
type ResolveOptions struct {
	AppID                      string
	AppDataDir                 string            // root folder owned by this app (required if bind mounts are used)
	AllowedMediaDirs           []AllowedMediaDir // optional shared media libraries granted by the user
	Settings                   map[string]string // explicit app settings (the ONLY variable source; host env is never used)
	AllowedPrivilegedServices  []string          // per-service signed exceptions from app.yaml
	AllowedHostNetworkServices []string          // per-service signed exceptions from app.yaml
}

// ResolveAndVerify enforces all Spike 1 root-boundary rules on composeYAML:
//  1. Caps input size and rejects multi-document YAML.
//  2. Validates the original YAML AST against the fixed field allowlist,
//     rejecting YAML anchors, aliases, merge keys (<<:), custom tags, duplicate
//     mapping keys, and valueless environment entries.
//  3. Loads and resolves via compose-go with ZERO host environment (only
//     opts.Settings) and SkipInclude/SkipExtends/SkipResolveLabels enabled.
//  4. Validates the resolved YAML AST against the same allowlist.
//  5. Enforces value-level security rules (no anonymous volumes, no Docker
//     socket, bind mounts strictly inside AppDataDir/AllowedMediaDirs with
//     component-wise symlink refusal including dangling symlinks, create_host_path
//     refused, no cross-app volumes or networks, safe tmpfs/shm_size, per-service
//     privileged/network_mode exceptions).
//  6. Doubles "$" to "$$" in scalar values only (never mapping keys), re-loads
//     through compose-go, and verifies the resolved meaning is byte-for-byte identical.
func ResolveAndVerify(ctx context.Context, composeYAML []byte, opts ResolveOptions) ([]byte, error) {
	if !appIDRe.MatchString(opts.AppID) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidAppID, opts.AppID)
	}
	if len(composeYAML) == 0 || len(composeYAML) > maxComposeYAMLBytes {
		return nil, fmt.Errorf("%w: compose file size out of bounds", ErrDisallowedField)
	}
	if opts.AppDataDir != "" {
		if !filepath.IsAbs(opts.AppDataDir) || filepath.Clean(opts.AppDataDir) != opts.AppDataDir {
			return nil, fmt.Errorf("%w: app data dir must be clean absolute path", ErrUnsafeVolume)
		}
	}
	for _, m := range opts.AllowedMediaDirs {
		if m.Path == "" || !filepath.IsAbs(m.Path) || filepath.Clean(m.Path) != m.Path {
			return nil, fmt.Errorf("%w: allowed media dir %q must be clean absolute path", ErrUnsafeVolume, m.Path)
		}
	}

	origDoc, err := parseSingleYAMLDoc(composeYAML)
	if err != nil {
		return nil, err
	}

	allowed := buildAllowedSet(opts)
	if bad := checkYAMLFields(origDoc, "", allowed); len(bad) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrDisallowedField, strings.Join(bad, ", "))
	}

	// Work inside an isolated empty 0700 directory so compose-go can never read
	// a stray .env file from the working directory.
	tmpDir, err := os.MkdirTemp("", "acasa-compose-check-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	inPath := filepath.Join(tmpDir, "compose.yaml")
	if err := os.WriteFile(inPath, composeYAML, 0o600); err != nil {
		return nil, err
	}

	firstYAML, firstProj, err := loadComposeStrict(ctx, inPath, opts.AppID, opts.Settings)
	if err != nil {
		return nil, err
	}

	resolvedDoc, err := parseSingleYAMLDoc(firstYAML)
	if err != nil {
		return nil, err
	}
	if badResolved := checkYAMLFields(resolvedDoc, "", allowed); len(badResolved) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrDisallowedField, strings.Join(badResolved, ", "))
	}

	if err := checkResolvedProject(firstProj, opts); err != nil {
		return nil, err
	}

	// Double "$" in scalar values only so Docker Compose produces the exact
	// checked values when it parses the resolved file.
	doubleDollarValues(resolvedDoc)
	outBytes, err := yaml.Marshal(resolvedDoc)
	if err != nil {
		return nil, err
	}

	outPath := filepath.Join(tmpDir, "resolved.yaml")
	if err := os.WriteFile(outPath, outBytes, 0o600); err != nil {
		return nil, err
	}

	// Reload with empty settings: a fully resolved file must need zero variables
	// and produce the exact same resolved YAML.
	secondYAML, _, err := loadComposeStrict(ctx, outPath, opts.AppID, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrRoundTripChanged, err)
	}
	if !bytes.Equal(firstYAML, secondYAML) {
		return nil, ErrRoundTripChanged
	}
	return outBytes, nil
}

func buildAllowedSet(opts ResolveOptions) map[string]bool {
	set := make(map[string]bool, len(baseAllowedFields)+2)
	for _, f := range baseAllowedFields {
		set[f] = true
	}
	if len(opts.AllowedPrivilegedServices) > 0 {
		set["services.*.privileged"] = true
	}
	if len(opts.AllowedHostNetworkServices) > 0 {
		set["services.*.network_mode"] = true
	}
	return set
}

func parseSingleYAMLDoc(raw []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("parse compose yaml: %w", err)
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		return nil, ErrMultiDocYAML
	}
	return &doc, nil
}

func loadComposeStrict(ctx context.Context, path, projectName string, settings map[string]string) ([]byte, *types.Project, error) {
	var missing []string
	lookup := func(o *loader.Options) {
		o.SkipNormalization = false
		o.SkipInclude = true
		o.SkipExtends = true
		o.SkipResolveLabels = true
		if o.Interpolate == nil {
			return
		}
		o.Interpolate.LookupValue = func(name string) (string, bool) {
			if settings != nil {
				if v, ok := settings[name]; ok {
					return v, true
				}
			}
			if !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
			return "", false
		}
	}
	opts, err := cli.NewProjectOptions(
		[]string{path},
		cli.WithName(projectName),
		cli.WithResolvedPaths(true),
		cli.WithLoadOptions(lookup),
	)
	if err != nil {
		return nil, nil, err
	}
	// Guarantee zero host os.Environ leaks into interpolation.
	opts.Environment = types.Mapping{}

	proj, err := opts.LoadProject(ctx)
	if err != nil {
		if len(missing) > 0 {
			return nil, nil, fmt.Errorf("%w: %s", ErrMissingSetting, strings.Join(missing, ", "))
		}
		return nil, nil, err
	}
	if len(missing) > 0 {
		return nil, nil, fmt.Errorf("%w: %s", ErrMissingSetting, strings.Join(missing, ", "))
	}
	marshaled, err := proj.MarshalYAML()
	if err != nil {
		return nil, nil, err
	}
	return marshaled, proj, nil
}

func checkYAMLFields(n *yaml.Node, at string, allowed map[string]bool) (bad []string) {
	if n == nil {
		return nil
	}
	if n.Anchor != "" {
		return []string{"yaml anchor &" + n.Anchor}
	}
	if n.Kind == yaml.AliasNode {
		return []string{"yaml alias *" + n.Value}
	}
	if !standardTag[n.ShortTag()] {
		return []string{"custom yaml tag " + n.Tag}
	}

	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			bad = append(bad, checkYAMLFields(c, at, allowed)...)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			// Sequence-form environment entries MUST carry "=" (e.g. "FOO=bar");
			// valueless "FOO" (including COMPOSE_PROJECT_NAME) is refused.
			if at == "services.*.environment" {
				if c.Kind != yaml.ScalarNode || !strings.Contains(c.Value, "=") {
					bad = append(bad, "environment entry without explicit value")
					continue
				}
			}
			bad = append(bad, checkYAMLFields(c, at, allowed)...)
		}
	case yaml.MappingNode:
		seenKeys := make(map[string]bool, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key, value := n.Content[i], n.Content[i+1]
			if key.Kind != yaml.ScalarNode || key.Anchor != "" || key.ShortTag() == "!!merge" || key.Value == "<<" || !standardTag[key.ShortTag()] {
				bad = append(bad, "disallowed yaml mapping key")
				continue
			}
			if seenKeys[key.Value] {
				bad = append(bad, "duplicate yaml key "+strings.TrimPrefix(at+"."+key.Value, "."))
				continue
			}
			seenKeys[key.Value] = true

			next := strings.TrimPrefix(at+"."+key.Value, ".")
			if !allowed[next] {
				next = strings.TrimPrefix(at+".*", ".")
				if !allowed[next] {
					bad = append(bad, strings.TrimPrefix(at+"."+key.Value, "."))
					continue
				}
			}
			if at == "services.*.environment" && value.ShortTag() == "!!null" {
				bad = append(bad, "environment "+key.Value+" has no value")
			}
			bad = append(bad, checkYAMLFields(value, next, allowed)...)
		}
	}
	return bad
}

func doubleDollarValues(n *yaml.Node) {
	for i, c := range n.Content {
		if n.Kind == yaml.MappingNode && i%2 == 0 {
			continue // Compose does not interpolate mapping keys
		}
		if c.Kind == yaml.ScalarNode {
			c.Value = strings.ReplaceAll(c.Value, "$", "$$")
		}
		doubleDollarValues(c)
	}
}

func checkResolvedProject(proj *types.Project, opts ResolveOptions) error {
	if len(proj.Services) == 0 {
		return errors.New("compose file defines no services")
	}

	prefix := opts.AppID + "_"

	// Named volumes must belong to this app (never steal another app's volume name).
	for volKey, vol := range proj.Volumes {
		if vol.External {
			return fmt.Errorf("%w: external volume %q is forbidden", ErrUnsafeVolume, volKey)
		}
		if vol.Name != "" && !strings.HasPrefix(vol.Name, prefix) {
			return fmt.Errorf("%w: volume %q custom name %q must start with %q", ErrUnsafeVolume, volKey, vol.Name, prefix)
		}
	}

	// Networks must also belong to this app (prevents attaching to another app's network).
	for netKey, netCfg := range proj.Networks {
		if netCfg.External {
			return fmt.Errorf("%w: external network %q is forbidden", ErrUnsafeVolume, netKey)
		}
		if netCfg.Name != "" && !strings.HasPrefix(netCfg.Name, prefix) {
			return fmt.Errorf("%w: network %q custom name %q must start with %q", ErrUnsafeVolume, netKey, netCfg.Name, prefix)
		}
	}

	for svcName, svc := range proj.Services {
		if !imageRefRe.MatchString(svc.Image) {
			return fmt.Errorf("service %q has invalid image %q", svcName, svc.Image)
		}
		if svc.Privileged && !slices.Contains(opts.AllowedPrivilegedServices, svcName) {
			return fmt.Errorf("%w: service %q sets privileged: true", ErrUnsafePrivilege, svcName)
		}
		if svc.NetworkMode != "" {
			if svc.NetworkMode != "host" || !slices.Contains(opts.AllowedHostNetworkServices, svcName) {
				return fmt.Errorf("%w: service %q sets network_mode: %q", ErrUnsafePrivilege, svcName, svc.NetworkMode)
			}
		}
		if int64(svc.ShmSize) < 0 || int64(svc.ShmSize) > maxShmSizeBytes {
			return fmt.Errorf("%w: service %q shm_size %d exceeds %d bytes", ErrUnsafeVolume, svcName, svc.ShmSize, maxShmSizeBytes)
		}
		for _, tmpfsEntry := range svc.Tmpfs {
			if err := checkTmpfsEntry(svcName, tmpfsEntry); err != nil {
				return err
			}
		}
		for k, v := range svc.Environment {
			if v == nil {
				return fmt.Errorf("%w: service %q environment %q has no value", ErrDisallowedField, svcName, k)
			}
		}
		for _, vol := range svc.Volumes {
			if err := checkVolumeMount(svcName, vol, proj.Volumes, opts); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkTmpfsEntry(svcName, entry string) error {
	target, rawOpts, _ := strings.Cut(entry, ":")
	if target == "" || !strings.HasPrefix(target, "/") || filepath.Clean(target) != target {
		return fmt.Errorf("%w: service %q has invalid tmpfs target %q", ErrUnsafeVolume, svcName, entry)
	}
	if rawOpts == "" {
		return nil
	}
	for opt := range strings.SplitSeq(rawOpts, ",") {
		o := strings.TrimSpace(strings.ToLower(opt))
		if o == "" {
			continue
		}
		key, val, hasVal := strings.Cut(o, "=")
		switch key {
		case "rw", "ro", "noexec", "nosuid", "nodev", "mode":
		case "size":
			if !hasVal {
				return fmt.Errorf("%w: service %q tmpfs size missing value", ErrUnsafeVolume, svcName)
			}
			sz, err := parseTmpfsSize(val)
			if err != nil || sz <= 0 || sz > maxTmpfsSizeBytes {
				return fmt.Errorf("%w: service %q tmpfs size %q exceeds limit", ErrUnsafeVolume, svcName, val)
			}
		default:
			// Refuses exec, suid, dev, and unknown mount options.
			return fmt.Errorf("%w: service %q tmpfs option %q is disallowed", ErrUnsafeVolume, svcName, opt)
		}
	}
	return nil
}

func parseTmpfsSize(s string) (int64, error) {
	if s == "" {
		return 0, errors.New("empty size")
	}
	mult := int64(1)
	last := s[len(s)-1]
	numPart := s
	switch last {
	case 'k':
		mult = 1 << 10
		numPart = s[:len(s)-1]
	case 'm':
		mult = 1 << 20
		numPart = s[:len(s)-1]
	case 'g':
		mult = 1 << 30
		numPart = s[:len(s)-1]
	}
	n, err := strconv.ParseInt(numPart, 10, 64)
	if err != nil || n < 0 || n > math.MaxInt64/mult {
		return 0, errors.New("invalid size")
	}
	return n * mult, nil
}

func checkVolumeMount(svcName string, vol types.ServiceVolumeConfig, declared types.Volumes, opts ResolveOptions) error {
	if vol.Target == "" || !strings.HasPrefix(vol.Target, "/") {
		return fmt.Errorf("%w: service %q has invalid mount target %q", ErrUnsafeVolume, svcName, vol.Target)
	}
	if strings.TrimSpace(vol.Source) == "" {
		return fmt.Errorf("%w: service %q uses an anonymous volume for %q", ErrUnsafeVolume, svcName, vol.Target)
	}
	lowerSrc := strings.ToLower(vol.Source)
	if strings.Contains(lowerSrc, "docker.sock") || strings.Contains(lowerSrc, "podman.sock") {
		return fmt.Errorf("%w: service %q attempts to mount container runtime socket %q", ErrUnsafeVolume, svcName, vol.Source)
	}

	switch vol.Type {
	case types.VolumeTypeVolume:
		if _, ok := declared[vol.Source]; !ok {
			return fmt.Errorf("%w: service %q references undeclared volume %q", ErrUnsafeVolume, svcName, vol.Source)
		}
		return nil
	case types.VolumeTypeBind:
		if vol.Bind != nil && vol.Bind.CreateHostPath {
			return fmt.Errorf("%w: service %q sets create_host_path: true on bind mount %q", ErrUnsafeVolume, svcName, vol.Source)
		}
		return checkBindSource(svcName, vol.Source, vol.ReadOnly, opts)
	default:
		return fmt.Errorf("%w: service %q uses unsupported mount type %q", ErrUnsafeVolume, svcName, vol.Type)
	}
}

func checkBindSource(svcName, source string, readOnly bool, opts ResolveOptions) error {
	cleanSrc := filepath.Clean(source)
	if !filepath.IsAbs(cleanSrc) || cleanSrc != source {
		return fmt.Errorf("%w: service %q bind source %q must be a clean absolute path", ErrUnsafeVolume, svcName, source)
	}

	// Check AllowedMediaDirs FIRST so a read-only media folder nested under
	// AppDataDir cannot be mounted read-write via the broader AppDataDir check.
	for _, media := range opts.AllowedMediaDirs {
		if ok, err := containsNoSymlinks(media.Path, cleanSrc); err != nil {
			return fmt.Errorf("%w: service %q bind source %q: %w", ErrUnsafeVolume, svcName, source, err)
		} else if ok {
			if media.ReadOnly && !readOnly {
				return fmt.Errorf("%w: service %q mounts read-only media dir %q read-write", ErrUnsafeVolume, svcName, media.Path)
			}
			return nil
		}
	}

	if opts.AppDataDir != "" {
		if ok, err := containsNoSymlinks(opts.AppDataDir, cleanSrc); err != nil {
			return fmt.Errorf("%w: service %q bind source %q: %w", ErrUnsafeVolume, svcName, source, err)
		} else if ok {
			return nil
		}
	}

	return fmt.Errorf("%w: service %q bind source %q is outside app data and allowed media directories", ErrUnsafeVolume, svcName, source)
}

// containsNoSymlinks reports whether target lies inside base and walks every
// path component beneath base with os.Lstat, refusing ANY symlink (including
// dangling or unreadable symlinks) and failing closed on non-ENOENT errors.
func containsNoSymlinks(base, target string) (bool, error) {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false, nil
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, nil
	}
	// Verify base itself is not a symlink.
	if st, err := os.Lstat(base); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return false, errors.New("base directory is a symlink")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if rel == "." {
		return true, nil
	}
	cur := base
	for seg := range strings.SplitSeq(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			// Remaining suffix does not exist yet; no symlink can exist under it.
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return false, fmt.Errorf("path component %q is a symlink", cur)
		}
	}
	return true, nil
}

// ProgressEvent represents one JSON line written by `docker compose --progress json`.
type ProgressEvent struct {
	ID       string `json:"id"`
	ParentID string `json:"parent_id,omitempty"`
	Text     string `json:"text,omitempty"`
	Status   string `json:"status,omitempty"`
	Current  int64  `json:"current,omitempty"`
	Total    int64  `json:"total,omitempty"`
	Percent  int    `json:"percent,omitempty"`
}

// ParseProgressLine parses one stderr line from `docker compose --progress json`.
func ParseProgressLine(line []byte) (ProgressEvent, error) {
	var ev ProgressEvent
	if err := json.Unmarshal(bytes.TrimSpace(line), &ev); err != nil {
		return ProgressEvent{}, err
	}
	return ev, nil
}

type layerKey struct {
	parent string
	id     string
}

// ProgressTracker aggregates per-layer download progress across Compose JSON
// events and tracks per-service health without integer overflows or unbounded growth.
type ProgressTracker struct {
	layers          map[layerKey][2]uint64 // [current, total]
	healthyServices map[string]bool
}

// NewProgressTracker creates a fresh Compose progress aggregator.
func NewProgressTracker() *ProgressTracker {
	return &ProgressTracker{
		layers:          map[layerKey][2]uint64{},
		healthyServices: map[string]bool{},
	}
}

// Apply updates aggregate progress from one ProgressEvent.
func (t *ProgressTracker) Apply(ev ProgressEvent) {
	if t.layers == nil {
		t.layers = map[layerKey][2]uint64{}
	}
	if t.healthyServices == nil {
		t.healthyServices = map[string]bool{}
	}
	if ev.ParentID != "" && ev.ID != "" && ev.Total > 0 {
		key := layerKey{parent: ev.ParentID, id: ev.ID}
		if _, exists := t.layers[key]; exists || len(t.layers) < maxProgressLayers {
			cur := max(ev.Current, 0)
			if cur > ev.Total {
				cur = ev.Total
			}
			t.layers[key] = [2]uint64{uint64(cur), uint64(ev.Total)}
		}
	}
	if ev.ID != "" && ev.ParentID == "" {
		text := strings.TrimSpace(ev.Text)
		if strings.EqualFold(text, "Healthy") {
			t.healthyServices[ev.ID] = true
		} else if strings.EqualFold(text, "Unhealthy") || strings.EqualFold(text, "Starting") {
			t.healthyServices[ev.ID] = false
		}
	}
}

// AllHealthy reports whether every service in expected has emitted "Healthy"
// (or, when expected is empty, whether at least one service is healthy and none
// are unhealthy).
func (t *ProgressTracker) AllHealthy(expected ...string) bool {
	if len(expected) > 0 {
		for _, svc := range expected {
			if !t.healthyServices[svc] {
				return false
			}
		}
		return true
	}
	if len(t.healthyServices) == 0 {
		return false
	}
	for _, ok := range t.healthyServices {
		if !ok {
			return false
		}
	}
	return true
}

// Totals returns overflow-safe aggregated downloaded bytes, total bytes, and percentage (0..100).
func (t *ProgressTracker) Totals() (downloaded, total uint64, percent int) {
	for _, pair := range t.layers {
		downloaded = satAddUint64(downloaded, pair[0])
		total = satAddUint64(total, pair[1])
	}
	if total > 0 {
		pct := int((float64(downloaded) / float64(total)) * 100.0)
		percent = min(max(pct, 0), 100)
	}
	return downloaded, total, percent
}

func satAddUint64(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}
