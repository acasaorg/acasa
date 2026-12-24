// Package storage inspects disks, SMART health and pools, builds two-phase
// Plan/Apply disk operations with identity re-verification, and writes a
// crash-resumable journal before every step. docs/architecture/storage.md
// explains the rules.
package storage

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Disk describes a physical block device discovered from lsblk.
type Disk struct {
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Model       string      `json:"model,omitempty"`
	Serial      string      `json:"serial,omitempty"`
	WWN         string      `json:"wwn,omitempty"`
	SizeBytes   uint64      `json:"size_bytes"`
	Transport   string      `json:"transport,omitempty"`
	Rotational  bool        `json:"rotational"`
	Removable   bool        `json:"removable"`
	PartTable   string      `json:"pttype,omitempty"`
	FSType      string      `json:"fstype,omitempty"`
	Label       string      `json:"label,omitempty"`
	UUID        string      `json:"uuid,omitempty"`
	MountPoints []string    `json:"mount_points"`
	Holders     []string    `json:"holders"`
	Children    []Partition `json:"children"`
}

// Partition describes a child partition or mapped volume on a Disk.
type Partition struct {
	Name        string   `json:"name"`
	Path        string   `json:"path"`
	Type        string   `json:"type,omitempty"`
	SizeBytes   uint64   `json:"size_bytes"`
	FSType      string   `json:"fstype,omitempty"`
	Label       string   `json:"label,omitempty"`
	UUID        string   `json:"uuid,omitempty"`
	MountPoints []string `json:"mount_points"`
	Holders     []string `json:"holders"`
}

// SMARTHealth holds parsed SMART attributes for one disk. Missing sensors stay
// nil rather than 0.
type SMARTHealth struct {
	Device              string `json:"device"`
	Supported           bool   `json:"supported"`
	Passed              *bool  `json:"passed,omitempty"`
	TemperatureC        *int64 `json:"temperature_c,omitempty"`
	PowerOnHours        *int64 `json:"power_on_hours,omitempty"`
	ReallocatedSectors  *int64 `json:"reallocated_sectors,omitempty"`
	PendingSectors      *int64 `json:"pending_sectors,omitempty"`
	UncorrectableErrors *int64 `json:"uncorrectable_errors,omitempty"`
	PercentageUsed      *int64 `json:"percentage_used,omitempty"`
}

// Pool describes a Btrfs, mdadm (read-only), or ZFS (read-only) storage pool.
type Pool struct {
	Name      string       `json:"name"`
	UUID      string       `json:"uuid,omitempty"`
	Kind      string       `json:"kind"` // btrfs, mdadm, zfs
	ReadOnly  bool         `json:"read_only"`
	Preview   bool         `json:"preview"`
	State     string       `json:"state,omitempty"`
	SizeBytes uint64       `json:"size_bytes,omitempty"`
	UsedBytes uint64       `json:"used_bytes,omitempty"`
	Devices   []PoolDevice `json:"devices"`
}

// PoolDevice is one member block device of a Pool.
type PoolDevice struct {
	Path      string       `json:"path"`
	SizeBytes uint64       `json:"size_bytes,omitempty"`
	UsedBytes uint64       `json:"used_bytes,omitempty"`
	Missing   bool         `json:"missing,omitempty"`
	Stats     *DeviceStats `json:"stats,omitempty"`
}

// DeviceStats holds Btrfs per-device I/O error counters.
type DeviceStats struct {
	WriteIOErrs    uint64 `json:"write_io_errs"`
	ReadIOErrs     uint64 `json:"read_io_errs"`
	FlushIOErrs    uint64 `json:"flush_io_errs"`
	CorruptionErrs uint64 `json:"corruption_errs"`
	GenerationErrs uint64 `json:"generation_errs"`
}

// HasErrors reports whether any Btrfs error counter is non-zero.
func (s DeviceStats) HasErrors() bool {
	return s.WriteIOErrs > 0 || s.ReadIOErrs > 0 || s.FlushIOErrs > 0 || s.CorruptionErrs > 0 || s.GenerationErrs > 0
}

// PartitionFingerprint captures a normalized child partition summary for Diff.
type PartitionFingerprint struct {
	Path      string `json:"path"`
	SizeBytes uint64 `json:"size_bytes"`
	FSType    string `json:"fstype,omitempty"`
	UUID      string `json:"uuid,omitempty"`
}

// DiskFingerprint captures every identity and state field that Apply must
// re-verify before touching a disk (docs/architecture/storage.md).
type DiskFingerprint struct {
	Path        string                 `json:"path"`
	Model       string                 `json:"model,omitempty"`
	Serial      string                 `json:"serial,omitempty"`
	WWN         string                 `json:"wwn,omitempty"`
	SizeBytes   uint64                 `json:"size_bytes"`
	PartTable   string                 `json:"pttype,omitempty"`
	FSType      string                 `json:"fstype,omitempty"`
	UUID        string                 `json:"uuid,omitempty"`
	MountPoints []string               `json:"mount_points"`
	Holders     []string               `json:"holders"`
	Partitions  []PartitionFingerprint `json:"partitions"`
}

// Fingerprint builds a normalized DiskFingerprint from d, aggregating all
// mounts, holders, and child partitions from the disk and its children.
func Fingerprint(d Disk) DiskFingerprint {
	mounts := append([]string(nil), d.MountPoints...)
	holders := append([]string(nil), d.Holders...)
	parts := make([]PartitionFingerprint, 0, len(d.Children))
	for _, ch := range d.Children {
		mounts = append(mounts, ch.MountPoints...)
		holders = append(holders, ch.Holders...)
		parts = append(parts, PartitionFingerprint{
			Path:      ch.Path,
			SizeBytes: ch.SizeBytes,
			FSType:    ch.FSType,
			UUID:      ch.UUID,
		})
	}
	slices.Sort(mounts)
	mounts = slices.Compact(mounts)
	slices.Sort(holders)
	holders = slices.Compact(holders)
	slices.SortFunc(parts, func(a, b PartitionFingerprint) int {
		if c := strings.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		if c := strings.Compare(a.UUID, b.UUID); c != 0 {
			return c
		}
		return strings.Compare(a.FSType, b.FSType)
	})
	if mounts == nil {
		mounts = []string{}
	}
	if holders == nil {
		holders = []string{}
	}
	return DiskFingerprint{
		Path:        d.Path,
		Model:       strings.TrimSpace(d.Model),
		Serial:      strings.TrimSpace(d.Serial),
		WWN:         strings.TrimSpace(d.WWN),
		SizeBytes:   d.SizeBytes,
		PartTable:   d.PartTable,
		FSType:      d.FSType,
		UUID:        d.UUID,
		MountPoints: mounts,
		Holders:     holders,
		Partitions:  parts,
	}
}

// Diff returns the names of every field that changed between a (planned) and
// b (live). An empty slice means the disk identity and state are identical.
func (a DiskFingerprint) Diff(b DiskFingerprint) []string {
	var changed []string
	if a.Path != b.Path {
		changed = append(changed, "path")
	}
	if a.Model != b.Model {
		changed = append(changed, "model")
	}
	if a.Serial != b.Serial {
		changed = append(changed, "serial")
	}
	if a.WWN != b.WWN {
		changed = append(changed, "wwn")
	}
	if a.SizeBytes != b.SizeBytes {
		changed = append(changed, "size_bytes")
	}
	if a.PartTable != b.PartTable {
		changed = append(changed, "pttype")
	}
	if a.FSType != b.FSType {
		changed = append(changed, "fstype")
	}
	if a.UUID != b.UUID {
		changed = append(changed, "uuid")
	}
	if !slices.Equal(a.MountPoints, b.MountPoints) {
		changed = append(changed, "mounts")
	}
	if !slices.Equal(a.Holders, b.Holders) {
		changed = append(changed, "holders")
	}
	if !slices.Equal(a.Partitions, b.Partitions) {
		changed = append(changed, "partitions")
	}
	return changed
}

// ParseLSBLK parses JSON output from `lsblk --json --bytes`.
// Non-partition child devices (such as LVM, LUKS crypt, mdadm raid, multipath,
// or dm volumes) are recorded as active Holders so in-use disks are always
// protected even when unmounted.
func ParseLSBLK(raw []byte) ([]Disk, error) {
	var doc struct {
		BlockDevices []lsblkNode `json:"blockdevices"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse lsblk json: %w", err)
	}
	disks := make([]Disk, 0, len(doc.BlockDevices))
	for _, n := range doc.BlockDevices {
		if n.Type != "disk" {
			continue
		}
		children, childHolders := collectPartitions(n.Children)
		holders := append([]string(nil), n.Holders...)
		holders = append(holders, childHolders...)
		d := Disk{
			Name:        n.Name,
			Path:        devicePath(n.Name, n.Path),
			Model:       strings.TrimSpace(n.Model),
			Serial:      strings.TrimSpace(n.Serial),
			WWN:         strings.TrimSpace(n.WWN),
			SizeBytes:   n.Size.uint64Val(),
			Transport:   n.Tran,
			Rotational:  n.Rota.boolVal(),
			Removable:   n.RM.boolVal(),
			PartTable:   n.PTType,
			FSType:      n.FSType,
			Label:       n.Label,
			UUID:        n.UUID,
			MountPoints: cleanStrings(n.allMounts()),
			Holders:     cleanStrings(holders),
			Children:    children,
		}
		disks = append(disks, d)
	}
	return disks, nil
}

type lsblkNode struct {
	Name        string      `json:"name"`
	Path        string      `json:"path"`
	Type        string      `json:"type"`
	Model       string      `json:"model"`
	Serial      string      `json:"serial"`
	WWN         string      `json:"wwn"`
	Size        flexUint64  `json:"size"`
	Tran        string      `json:"tran"`
	Rota        flexBool    `json:"rota"`
	RM          flexBool    `json:"rm"`
	PTType      string      `json:"pttype"`
	FSType      string      `json:"fstype"`
	Label       string      `json:"label"`
	UUID        string      `json:"uuid"`
	MountPoint  *string     `json:"mountpoint"`
	MountPoints []*string   `json:"mountpoints"`
	Holders     []string    `json:"holders"`
	Children    []lsblkNode `json:"children"`
}

func (n lsblkNode) allMounts() []string {
	var out []string
	if n.MountPoint != nil && *n.MountPoint != "" {
		out = append(out, *n.MountPoint)
	}
	for _, mp := range n.MountPoints {
		if mp != nil && *mp != "" {
			out = append(out, *mp)
		}
	}
	return out
}

func collectPartitions(nodes []lsblkNode) (parts []Partition, holders []string) {
	parts = make([]Partition, 0, len(nodes))
	for _, n := range nodes {
		nodeHolders := append([]string(nil), n.Holders...)
		if n.Type != "" && n.Type != "part" {
			desc := n.Type
			if n.Name != "" {
				desc = n.Type + ":" + n.Name
			}
			holders = append(holders, desc)
			nodeHolders = append(nodeHolders, desc)
		}
		var subParts []Partition
		var subHolders []string
		if len(n.Children) > 0 {
			subParts, subHolders = collectPartitions(n.Children)
			holders = append(holders, subHolders...)
			nodeHolders = append(nodeHolders, subHolders...)
		}
		parts = append(parts, Partition{
			Name:        n.Name,
			Path:        devicePath(n.Name, n.Path),
			Type:        n.Type,
			SizeBytes:   n.Size.uint64Val(),
			FSType:      n.FSType,
			Label:       n.Label,
			UUID:        n.UUID,
			MountPoints: cleanStrings(n.allMounts()),
			Holders:     cleanStrings(nodeHolders),
		})
		parts = append(parts, subParts...)
	}
	return parts, cleanStrings(holders)
}

func devicePath(name, p string) string {
	if p != "" {
		return p
	}
	if name == "" {
		return ""
	}
	if strings.HasPrefix(name, "/dev/") {
		return name
	}
	return "/dev/" + name
}

func cleanStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

type flexUint64 uint64

func (f *flexUint64) UnmarshalJSON(data []byte) error {
	s := strings.TrimSpace(string(data))
	if s == "null" || s == `""` {
		*f = 0
		return nil
	}
	s = strings.Trim(s, `"`)
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return err
	}
	*f = flexUint64(v)
	return nil
}

func (f flexUint64) uint64Val() uint64 { return uint64(f) }

type flexBool bool

func (f *flexBool) UnmarshalJSON(data []byte) error {
	s := strings.Trim(strings.TrimSpace(string(data)), `"`)
	switch strings.ToLower(s) {
	case "true", "1":
		*f = true
	case "false", "0", "", "null":
		*f = false
	default:
		return fmt.Errorf("invalid bool %q", s)
	}
	return nil
}

func (f flexBool) boolVal() bool { return bool(f) }

// ParseSMART parses JSON output from `smartctl --json=c`. Missing or partial
// sensor fields stay nil rather than defaulting to 0 or false.
func ParseSMART(device string, raw []byte) (SMARTHealth, error) {
	var doc struct {
		SmartSupport struct {
			Available bool `json:"available"`
			Enabled   bool `json:"enabled"`
		} `json:"smart_support"`
		SmartStatus *struct {
			Passed *bool `json:"passed"`
		} `json:"smart_status"`
		Temperature *struct {
			Current *int64 `json:"current"`
		} `json:"temperature"`
		PowerOnTime *struct {
			Hours *int64 `json:"hours"`
		} `json:"power_on_time"`
		ATASmartAttributes *struct {
			Table []struct {
				ID  int `json:"id"`
				Raw struct {
					Value *int64 `json:"value"`
				} `json:"raw"`
			} `json:"table"`
		} `json:"ata_smart_attributes"`
		NVMeHealthLog *struct {
			Temperature    *int64 `json:"temperature"`
			PercentageUsed *int64 `json:"percentage_used"`
			PowerOnHours   *int64 `json:"power_on_hours"`
			MediaErrors    *int64 `json:"media_errors"`
		} `json:"nvme_smart_health_information_log"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return SMARTHealth{}, fmt.Errorf("parse smartctl json: %w", err)
	}

	h := SMARTHealth{
		Device:    device,
		Supported: doc.SmartSupport.Available || doc.SmartStatus != nil || doc.NVMeHealthLog != nil,
	}
	if doc.SmartStatus != nil && doc.SmartStatus.Passed != nil {
		p := *doc.SmartStatus.Passed
		h.Passed = &p
	}
	if doc.Temperature != nil && doc.Temperature.Current != nil {
		t := *doc.Temperature.Current
		h.TemperatureC = &t
	}
	if doc.PowerOnTime != nil && doc.PowerOnTime.Hours != nil {
		hrs := *doc.PowerOnTime.Hours
		h.PowerOnHours = &hrs
	}
	if doc.ATASmartAttributes != nil {
		for _, attr := range doc.ATASmartAttributes.Table {
			if attr.Raw.Value == nil {
				continue
			}
			v := *attr.Raw.Value
			switch attr.ID {
			case 5:
				h.ReallocatedSectors = &v
			case 197:
				h.PendingSectors = &v
			case 198:
				h.UncorrectableErrors = &v
			}
		}
	}
	if doc.NVMeHealthLog != nil {
		if doc.NVMeHealthLog.PercentageUsed != nil {
			pct := *doc.NVMeHealthLog.PercentageUsed
			h.PercentageUsed = &pct
		}
		if doc.NVMeHealthLog.MediaErrors != nil {
			errs := *doc.NVMeHealthLog.MediaErrors
			h.UncorrectableErrors = &errs
		}
		if h.TemperatureC == nil && doc.NVMeHealthLog.Temperature != nil {
			t := *doc.NVMeHealthLog.Temperature
			h.TemperatureC = &t
		}
		if h.PowerOnHours == nil && doc.NVMeHealthLog.PowerOnHours != nil {
			hrs := *doc.NVMeHealthLog.PowerOnHours
			h.PowerOnHours = &hrs
		}
	}
	return h, nil
}

// ParseBtrfsShow parses the text output of `btrfs filesystem show --raw`.
func ParseBtrfsShow(text string) []Pool {
	var (
		pools        []Pool
		current      *Pool
		totalDevices int
	)
	flush := func() {
		if current == nil {
			return
		}
		if totalDevices > 0 && len(current.Devices) < totalDevices {
			current.State = "degraded"
		}
		pools = append(pools, *current)
	}
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "Label:") {
			flush()
			totalDevices = 0
			afterLabel := strings.TrimPrefix(trimmed, "Label:")
			var rawLabel, rawUUID string
			if idx := strings.LastIndex(afterLabel, "uuid:"); idx >= 0 {
				rawLabel = strings.TrimSpace(afterLabel[:idx])
				rawUUID = strings.TrimSpace(afterLabel[idx+len("uuid:"):])
			} else {
				rawLabel = strings.TrimSpace(afterLabel)
			}
			name := ""
			if rawLabel != "none" {
				if len(rawLabel) >= 2 && rawLabel[0] == '\'' && rawLabel[len(rawLabel)-1] == '\'' {
					name = rawLabel[1 : len(rawLabel)-1]
				} else {
					name = rawLabel
				}
			}
			current = &Pool{
				Name:    name,
				UUID:    rawUUID,
				Kind:    "btrfs",
				Preview: true,
				State:   "healthy",
				Devices: []PoolDevice{},
			}
			continue
		}
		if current == nil {
			continue
		}
		if strings.HasPrefix(trimmed, "Total devices ") {
			fields := strings.Fields(trimmed)
			if len(fields) >= 3 {
				totalDevices, _ = strconv.Atoi(fields[2])
			}
			for i := 0; i < len(fields)-2; i++ {
				if fields[i] == "bytes" && fields[i+1] == "used" {
					current.UsedBytes, _ = strconv.ParseUint(fields[i+2], 10, 64)
				}
			}
			continue
		}
		if strings.Contains(trimmed, "Some devices missing") {
			current.State = "degraded"
			continue
		}
		if strings.HasPrefix(trimmed, "devid ") {
			dev := parseBtrfsDevLine(trimmed)
			if dev.Path != "" || dev.Missing {
				if dev.Missing {
					current.State = "degraded"
				}
				current.Devices = append(current.Devices, dev)
				current.SizeBytes += dev.SizeBytes
			}
		}
	}
	flush()
	return pools
}

func parseBtrfsDevLine(line string) PoolDevice {
	var dev PoolDevice
	head := line
	if idx := strings.Index(line, " path "); idx >= 0 {
		head = line[:idx]
		dev.Path = strings.TrimSpace(line[idx+len(" path "):])
	}
	fields := strings.Fields(head)
	for i := 0; i < len(fields)-1; i++ {
		switch fields[i] {
		case "size":
			dev.SizeBytes, _ = strconv.ParseUint(fields[i+1], 10, 64)
		case "used":
			dev.UsedBytes, _ = strconv.ParseUint(fields[i+1], 10, 64)
		}
	}
	if dev.Path == "MISSING" || strings.Contains(line, "MISSING") {
		dev.Missing = true
	}
	return dev
}

// ParseBtrfsDevStats parses output from `btrfs device stats <mountpoint>`.
func ParseBtrfsDevStats(text string) map[string]DeviceStats {
	out := map[string]DeviceStats{}
	for line := range strings.SplitSeq(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "[") {
			continue
		}
		dev, afterBracket, ok := strings.Cut(trimmed[1:], "].")
		if !ok || dev == "" {
			continue
		}
		fields := strings.Fields(afterBracket)
		if len(fields) != 2 {
			continue
		}
		key, valStr := fields[0], fields[1]
		val, err := strconv.ParseUint(valStr, 10, 64)
		if err != nil {
			continue
		}
		st := out[dev]
		switch key {
		case "write_io_errs":
			st.WriteIOErrs = val
		case "read_io_errs":
			st.ReadIOErrs = val
		case "flush_io_errs":
			st.FlushIOErrs = val
		case "corruption_errs":
			st.CorruptionErrs = val
		case "generation_errs":
			st.GenerationErrs = val
		default:
			continue
		}
		out[dev] = st
	}
	return out
}

var mdHealthRe = regexp.MustCompile(`\[[U_]+\]`)

// ParseMDStat parses /proc/mdstat into read-only mdadm Pool entries.
func ParseMDStat(text string) []Pool {
	var pools []Pool
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) >= 4 && strings.HasPrefix(fields[0], "md") && fields[1] == ":" {
			p := Pool{
				Name:     fields[0],
				Kind:     "mdadm",
				ReadOnly: true,
				State:    fields[2],
				Devices:  []PoolDevice{},
			}
			for _, tok := range fields[3:] {
				name, rest, hasIdx := strings.Cut(tok, "[")
				if hasIdx && name != "" {
					failed := strings.Contains(rest, "(F)")
					if failed {
						p.State = "degraded"
					}
					p.Devices = append(p.Devices, PoolDevice{
						Path:    "/dev/" + name,
						Missing: failed,
					})
				}
			}
			pools = append(pools, p)
			continue
		}
		// Inspect the status line following an md header for degraded [U_] indicators.
		if len(pools) > 0 {
			if match := mdHealthRe.FindString(line); match != "" && strings.Contains(match, "_") {
				pools[len(pools)-1].State = "degraded"
			}
		}
	}
	return pools
}

// ParseZPoolList parses `zpool list -Hp -o name,size,alloc,health` into read-only ZFS pools.
func ParseZPoolList(text string) []Pool {
	var pools []Pool
	for line := range strings.SplitSeq(text, "\n") {
		clean := strings.TrimRight(line, "\r\n")
		if clean == "" {
			continue
		}
		fields := strings.Split(clean, "\t")
		if len(fields) < 4 || fields[0] == "" {
			continue
		}
		size, _ := strconv.ParseUint(fields[1], 10, 64)
		alloc, _ := strconv.ParseUint(fields[2], 10, 64)
		pools = append(pools, Pool{
			Name:      fields[0],
			Kind:      "zfs",
			ReadOnly:  true,
			SizeBytes: size,
			UsedBytes: alloc,
			State:     strings.ToLower(fields[3]),
			Devices:   []PoolDevice{},
		})
	}
	return pools
}
