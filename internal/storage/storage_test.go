package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseLSBLKAndSMARTAndPools(t *testing.T) {
	t.Parallel()

	lsblkJSON := `{
		"blockdevices": [
			{
				"name": "nvme0n1", "path": "/dev/nvme0n1", "type": "disk",
				"model": "Samsung 990 PRO", "serial": "S1234", "wwn": "eui.0001",
				"size": 1000204886016, "tran": "nvme", "rota": false, "rm": false, "pttype": "gpt",
				"children": [
					{"name": "nvme0n1p1", "path": "/dev/nvme0n1p1", "type": "part", "size": 536870912, "fstype": "vfat", "mountpoints": ["/boot/efi"]},
					{"name": "nvme0n1p2", "path": "/dev/nvme0n1p2", "type": "part", "size": 999667965952, "fstype": "ext4", "mountpoints": ["/"]}
				]
			},
			{
				"name": "sda", "path": "/dev/sda", "type": "disk",
				"model": "WDC WD40EFZX", "serial": "WD-AAA1", "wwn": "0x50014ee21",
				"size": "4000787030016", "tran": "sata", "rota": true, "rm": false
			},
			{
				"name": "sdd", "path": "/dev/sdd", "type": "disk",
				"model": "LUKS Disk", "serial": "LUK-1", "wwn": "0x99", "size": 1000000000,
				"children": [
					{
						"name": "sdd1", "path": "/dev/sdd1", "type": "part", "size": 1000000000, "fstype": "crypto_LUKS",
						"children": [
							{"name": "cryptdata", "path": "/dev/mapper/cryptdata", "type": "crypt", "size": 999000000}
						]
					}
				]
			},
			{"name": "/dev/sde", "type": "disk", "model": "PathsFlag", "serial": "P-1", "size": 1024},
			{"name": "loop0", "path": "/dev/loop0", "type": "loop", "size": 1048576}
		]
	}`
	disks, err := ParseLSBLK([]byte(lsblkJSON))
	if err != nil {
		t.Fatalf("ParseLSBLK: %v", err)
	}
	if len(disks) != 4 {
		t.Fatalf("len(disks) = %d, want 4 (loop0 excluded)", len(disks))
	}
	if !isProtectedDisk(Fingerprint(disks[0]), disks[0], nil) {
		t.Errorf("OS disk nvme0n1 must be protected")
	}
	if isProtectedDisk(Fingerprint(disks[1]), disks[1], nil) {
		t.Errorf("unused disk sda should not be protected")
	}
	// Unmounted disk with active crypt child must be detected as held and protected.
	if !isProtectedDisk(Fingerprint(disks[2]), disks[2], nil) || !slices.Contains(disks[2].Holders, "crypt:cryptdata") {
		t.Errorf("LUKS disk sdd must be protected via crypt child holder: %+v", disks[2])
	}
	if disks[3].Path != "/dev/sde" {
		t.Errorf("lsblk --paths device path = %q, want /dev/sde", disks[3].Path)
	}

	// SMART: ATA + partial missing fields stay nil + NVMe 0°C preserved.
	smartJSON := `{
		"smart_support": {"available": true, "enabled": true},
		"smart_status": {"passed": true},
		"temperature": {"current": 36},
		"power_on_time": {"hours": 1420},
		"ata_smart_attributes": {
			"table": [
				{"id": 5, "raw": {"value": 2}},
				{"id": 197, "raw": {"value": 0}}
			]
		}
	}`
	smart, err := ParseSMART("/dev/sda", []byte(smartJSON))
	if err != nil {
		t.Fatalf("ParseSMART: %v", err)
	}
	if !smart.Supported || smart.Passed == nil || !*smart.Passed || *smart.TemperatureC != 36 || *smart.ReallocatedSectors != 2 || smart.UncorrectableErrors != nil {
		t.Errorf("unexpected SMART: %+v", smart)
	}
	partialSMART, err := ParseSMART("/dev/nvme0", []byte(`{"smart_status":{},"nvme_smart_health_information_log":{"temperature":0}}`))
	if err != nil {
		t.Fatal(err)
	}
	if partialSMART.Passed != nil || partialSMART.PercentageUsed != nil || partialSMART.PowerOnHours != nil || partialSMART.TemperatureC == nil || *partialSMART.TemperatureC != 0 {
		t.Errorf("partial NVMe SMART should preserve nil and 0C: %+v", partialSMART)
	}

	// Btrfs show: real FS bytes used, MISSING device, Label: none vs Label: 'none', Label containing uuid:.
	btrfsShow := `Label: 'media uuid: v1'  uuid: 11111111-2222-3333-4444-555555555555
	Total devices 2 FS bytes used 1048576
	devid    1 size 4000787030016 used 1073741824 path /dev/sda
	devid    2 size 0 used 0 path MISSING
Label: none  uuid: 22222222-2222-3333-4444-555555555555
	Total devices 1 FS bytes used 4096
	devid    1 size 1000000 used 4096 path /dev/disk/by label/data
Label: 'none'  uuid: 33333333-2222-3333-4444-555555555555
	Total devices 1 FS bytes used 0
	devid    1 size 1000000 used 0 path /dev/sdc
`
	btrfsPools := ParseBtrfsShow(btrfsShow)
	if len(btrfsPools) != 3 {
		t.Fatalf("len(btrfsPools) = %d, want 3", len(btrfsPools))
	}
	if btrfsPools[0].Name != "media uuid: v1" || btrfsPools[0].UUID != "11111111-2222-3333-4444-555555555555" ||
		btrfsPools[0].UsedBytes != 1048576 || btrfsPools[0].State != "degraded" || !btrfsPools[0].Devices[1].Missing {
		t.Errorf("unexpected btrfs pool[0]: %+v", btrfsPools[0])
	}
	if btrfsPools[1].Name != "" || btrfsPools[1].Devices[0].Path != "/dev/disk/by label/data" {
		t.Errorf("unexpected btrfs pool[1]: %+v", btrfsPools[1])
	}
	if btrfsPools[2].Name != "none" {
		t.Errorf("literal 'none' label = %q, want \"none\"", btrfsPools[2].Name)
	}

	// Btrfs device stats: spaces in path + ignore unknown keys.
	devStats := ParseBtrfsDevStats("[/dev/disk/by label/a].read_io_errs     3\n[/dev/unknown].bogus_key 9\n")
	if !devStats["/dev/disk/by label/a"].HasErrors() || devStats["/dev/disk/by label/a"].ReadIOErrs != 3 {
		t.Errorf("unexpected devStats: %+v", devStats)
	}
	if _, exists := devStats["/dev/unknown"]; exists {
		t.Errorf("unknown stat key should not insert map entry")
	}

	// mdadm: active degraded [U_] + inactive array first device + (F) failed device.
	mdText := "Personalities : [raid1]\nmd0 : active raid1 sdb1[1](F) sda1[0]\n      1047552 blocks [2/1] [U_]\nmd2 : inactive sda3[0](S) sdb3[1](S)\n"
	mdPools := ParseMDStat(mdText)
	if len(mdPools) != 2 || mdPools[0].State != "degraded" || !mdPools[0].Devices[0].Missing || len(mdPools[1].Devices) != 2 {
		t.Errorf("unexpected mdadm pools: %+v", mdPools)
	}

	zPools := ParseZPoolList("tank\t8000000000000\t1200000000000\tONLINE\n")
	if len(zPools) != 1 || !zPools[0].ReadOnly || zPools[0].Kind != "zfs" || zPools[0].State != "online" {
		t.Errorf("unexpected zfs pools: %+v", zPools)
	}
}

func TestPlanValidationProtectedSiblingBtrfsZeroSizeAndSwapRefusal(t *testing.T) {
	t.Parallel()

	disks := sampleDisks()
	// Add a two-disk mounted Btrfs mirror where only sde carries the mountpoint; sdf shares the UUID.
	disks = append(disks,
		Disk{Name: "sde", Path: "/dev/sde", Model: "Mirror", Serial: "M-1", SizeBytes: 2 << 40, FSType: "btrfs", UUID: "btrfs-mirror-uuid", MountPoints: []string{"/srv/acasa/mirror"}},
		Disk{Name: "sdf", Path: "/dev/sdf", Model: "Mirror", Serial: "M-2", SizeBytes: 2 << 40, FSType: "btrfs", UUID: "btrfs-mirror-uuid"},
		Disk{Name: "sdg", Path: "/dev/sdg", Model: "EmptyCard", Serial: "CARD-0", SizeBytes: 0},
		Disk{Name: "sdh", Path: "/dev/sdh", Model: "NoID", SizeBytes: 1 << 40},
	)
	insp := &fakeInspector{disks: disks}
	runner := &fakeRunner{}
	mgr := NewManager(insp, runner, filepath.Join(t.TempDir(), "journal.json"), nil)

	// RAID 5/6/0 refused.
	for _, bad := range []string{"raid5", "raid6", "raid0"} {
		if _, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
			Label: "pool", Profile: bad, Devices: []string{"/dev/sda", "/dev/sdb", "/dev/sdc"},
		}); !errors.Is(err, ErrUnsupportedProfile) {
			t.Errorf("profile %s: err = %v, want ErrUnsupportedProfile", bad, err)
		}
	}

	// Secondary Btrfs sibling disk /dev/sdf must be protected via shared mounted UUID!
	if _, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "pool", Profile: ProfileSingle, Devices: []string{"/dev/sdf"},
	}); !errors.Is(err, ErrDiskProtected) {
		t.Errorf("secondary Btrfs sibling disk: err = %v, want ErrDiskProtected", err)
	}

	// Zero-size disk and unidentifiable disk (no serial/WWN) must be refused.
	if _, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "pool", Profile: ProfileSingle, Devices: []string{"/dev/sdg"},
	}); !errors.Is(err, ErrDiskZeroSize) {
		t.Errorf("zero-size disk: err = %v, want ErrDiskZeroSize", err)
	}
	if _, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "pool", Profile: ProfileSingle, Devices: []string{"/dev/sdh"},
	}); !errors.Is(err, ErrDiskUnidentifiable) {
		t.Errorf("unidentifiable disk: err = %v, want ErrDiskUnidentifiable", err)
	}

	// Plan a RAID 1 pool on /dev/sda and /dev/sdb.
	plan, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "family", Profile: ProfileRAID1, Devices: []string{"/dev/sda", "/dev/sdb"},
	})
	if err != nil {
		t.Fatalf("PlanCreatePool: %v", err)
	}
	if got, err := mgr.GetPlan(plan.ID); err != nil || got.Challenge != plan.Challenge {
		t.Fatalf("GetPlan: %+v, %v", got, err)
	}
	// Every step must include "--" before positional device arguments.
	for _, st := range plan.Steps {
		if !slices.Contains(st.Command.Args, "--") {
			t.Errorf("step %s missing '--' separator: %+v", st.ID, st.Command)
		}
	}

	// Diff catches Model and child partition FSType changes too.
	planMod, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "mtest", Profile: ProfileSingle, Devices: []string{"/dev/sdc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	insp.disks[3].Children = []Partition{{Name: "sdc1", Path: "/dev/sdc1", SizeBytes: 1024, FSType: "ext4", UUID: "u1"}}
	if err := mgr.Apply(t.Context(), planMod.ID); !errors.Is(err, ErrDiskChanged) {
		t.Fatalf("partition added between Plan and Apply: err = %v, want ErrDiskChanged", err)
	}
	insp.disks[3].Children = nil

	// Swap /dev/sdb with another disk of the EXACT same size (different serial).
	insp.disks[2].Serial = "WD-SWAPPED-999"
	if err := mgr.Apply(t.Context(), plan.ID); !errors.Is(err, ErrDiskChanged) {
		t.Fatalf("same-size disk swap: err = %v, want ErrDiskChanged", err)
	}
	if len(runner.ran) != 0 {
		t.Fatalf("zero commands must run when disk changed, ran %d", len(runner.ran))
	}
	// Plan is single-use: retrying with the same ID must fail even if the disk is put back.
	insp.disks[2].Serial = "WD-BBB2"
	if err := mgr.Apply(t.Context(), plan.ID); !errors.Is(err, ErrPlanNotFound) {
		t.Fatalf("replay plan: err = %v, want ErrPlanNotFound", err)
	}
}

func TestConcurrencyResumeHardeningAndMountUnitInjection(t *testing.T) {
	t.Parallel()

	insp := &fakeInspector{disks: sampleDisks()}
	journalPath := filepath.Join(t.TempDir(), "storage-journal.json")

	// 1. Concurrent Apply calls are serialized/refused cleanly with -race.
	started := make(chan struct{})
	release := make(chan struct{})
	slowRunner := &fakeRunner{
		onRun: func() {
			select {
			case started <- struct{}{}:
			default:
			}
			<-release
		},
	}
	mgrRace := NewManager(insp, slowRunner, journalPath, nil)
	p1, err := mgrRace.PlanCreatePool(t.Context(), CreatePoolRequest{Label: "p1", Profile: ProfileSingle, Devices: []string{"/dev/sda"}})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := mgrRace.PlanCreatePool(t.Context(), CreatePoolRequest{Label: "p2", Profile: ProfileSingle, Devices: []string{"/dev/sdb"}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var err1 atomic.Pointer[error]
	wg.Go(func() {
		e := mgrRace.Apply(t.Context(), p1.ID)
		err1.Store(&e)
	})
	<-started
	if err := mgrRace.Apply(t.Context(), p2.ID); !errors.Is(err, ErrJournalOpen) {
		t.Errorf("concurrent Apply: err = %v, want ErrJournalOpen", err)
	}
	if err := mgrRace.DiscardJournal(); !errors.Is(err, ErrJournalOpen) {
		t.Errorf("concurrent DiscardJournal: err = %v, want ErrJournalOpen", err)
	}
	close(release)
	wg.Wait()
	if *err1.Load() != nil {
		t.Fatalf("first Apply failed: %v", *err1.Load())
	}

	// 1b. Plan expiry and AllowDestructive refusal run zero commands.
	baseNow := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	expRunner := &fakeRunner{}
	mgrExp := NewManager(insp, expRunner, filepath.Join(t.TempDir(), "exp-journal.json"), nil)
	mgrExp.now = func() time.Time { return baseNow }
	expPlan, err := mgrExp.PlanCreatePool(t.Context(), CreatePoolRequest{Label: "exp", Profile: ProfileSingle, Devices: []string{"/dev/sda"}})
	if err != nil {
		t.Fatal(err)
	}
	baseNow = baseNow.Add(PlanLifetime + time.Second)
	if err := mgrExp.Apply(t.Context(), expPlan.ID); !errors.Is(err, ErrPlanExpired) {
		t.Fatalf("expired plan: err = %v, want ErrPlanExpired", err)
	}
	blockedErr := errors.New("dev build refused")
	mgrBlocked := NewManager(insp, expRunner, filepath.Join(t.TempDir(), "blk-journal.json"), func() error { return blockedErr })
	blkPlan, err := mgrBlocked.PlanCreatePool(t.Context(), CreatePoolRequest{Label: "blk", Profile: ProfileSingle, Devices: []string{"/dev/sda"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgrBlocked.Apply(t.Context(), blkPlan.ID); !errors.Is(err, blockedErr) {
		t.Fatalf("blocked apply: err = %v, want %v", err, blockedErr)
	}
	if len(expRunner.ran) != 0 {
		t.Fatalf("expected 0 commands for expired/blocked plans, ran %d", len(expRunner.ran))
	}

	// 2. Crash & Resume security checks.
	failErr := errors.New("simulated power cut")
	runner := &fakeRunner{failOnCall: 2, failErr: failErr}
	mgr := NewManager(insp, runner, journalPath, nil)
	plan, err := mgr.PlanCreatePool(t.Context(), CreatePoolRequest{
		Label: "data", Profile: ProfileRAID1, Devices: []string{"/dev/sda", "/dev/sdb"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.Apply(t.Context(), plan.ID); !errors.Is(err, failErr) {
		t.Fatalf("step 2 fail: err = %v, want %v", err, failErr)
	}

	// If a target disk becomes mounted before Resume, Resume MUST refuse.
	insp.disks[2].MountPoints = []string{"/mnt/unexpected"}
	if err := mgr.Resume(t.Context()); !errors.Is(err, ErrDiskProtected) {
		t.Fatalf("Resume on newly mounted disk: err = %v, want ErrDiskProtected", err)
	}
	insp.disks[2].MountPoints = nil

	// Clear fault and Resume: completes remaining 2 steps and removes journal.
	runner.failOnCall = 0
	runner.ran = nil
	if err := mgr.Resume(t.Context()); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if len(runner.ran) != 2 || runner.ran[0].Program != "wipefs" || runner.ran[1].Program != "mkfs.btrfs" {
		t.Fatalf("Resume ran %+v, want wipefs then mkfs.btrfs", runner.ran)
	}
	if _, err := mgr.ReadJournal(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("journal should be removed after Resume: %v", err)
	}

	// Empty/corrupted or tampered journal must be refused by Resume.
	if err := os.WriteFile(journalPath, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Resume(t.Context()); !errors.Is(err, ErrJournalInvalid) {
		t.Errorf("empty journal Resume: err = %v, want ErrJournalInvalid", err)
	}
	tampered := `{"disks":[{"path":"/dev/sda","serial":"WD-AAA1","wwn":"0x1","size_bytes":4398046511104}],"steps":[{"id":"bad","status":"pending","command":{"program":"sh","args":["-c","rm -rf /"]}}]}`
	if err := os.WriteFile(journalPath, []byte(tampered), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Resume(t.Context()); !errors.Is(err, ErrJournalInvalid) {
		t.Errorf("tampered journal Resume: err = %v, want ErrJournalInvalid", err)
	}
	_ = mgr.DiscardJournal()

	// 3. RenderMountUnit binds by UUID with nofail, and rejects systemd injection attempts.
	unit, err := RenderMountUnit("11111111-2222-3333-4444-555555555555", "/srv/acasa/data", "btrfs")
	if err != nil || !strings.Contains(unit, "What=UUID=11111111-2222-3333-4444-555555555555") || !strings.Contains(unit, "nofail") {
		t.Errorf("unexpected mount unit: %q, %v", unit, err)
	}
	for _, bad := range []struct{ uuid, where, fstype string }{
		{"bad uuid", "/srv/acasa/data", "btrfs"},
		{"1111-2222\\", "/srv/acasa/data", "btrfs"},
		{"1111-2222", "/", "btrfs"},
		{"1111-2222", "/srv/acasa/../etc", "btrfs"},
		{"1111-2222", "/srv/acasa/data/", "btrfs"},
		{"1111-2222", "/srv/acasa/%n", "btrfs"},
		{"1111-2222", "/srv/acasa/data\\", "btrfs"},
		{"1111-2222", "/srv/acasa/data\t", "btrfs"},
		{"1111-2222", "/srv/acasa/data", "btrfs\nExecStart=/bin/sh"},
	} {
		if _, err := RenderMountUnit(bad.uuid, bad.where, bad.fstype); err == nil {
			t.Errorf("RenderMountUnit(%+v) should have been rejected", bad)
		}
	}
}

func sampleDisks() []Disk {
	return []Disk{
		{
			Name: "nvme0n1", Path: "/dev/nvme0n1", Model: "OS SSD", Serial: "OS-1", WWN: "eui.0",
			SizeBytes: 500 << 30, Children: []Partition{{Name: "nvme0n1p1", Path: "/dev/nvme0n1p1", MountPoints: []string{"/"}}},
		},
		{Name: "sda", Path: "/dev/sda", Model: "WD Red", Serial: "WD-AAA1", WWN: "0x1", SizeBytes: 4 << 40},
		{Name: "sdb", Path: "/dev/sdb", Model: "WD Red", Serial: "WD-BBB2", WWN: "0x2", SizeBytes: 4 << 40},
		{Name: "sdc", Path: "/dev/sdc", Model: "WD Red", Serial: "WD-CCC3", WWN: "0x3", SizeBytes: 4 << 40},
	}
}

type fakeInspector struct {
	mu    sync.Mutex
	disks []Disk
}

func (f *fakeInspector) ListDisks(context.Context) ([]Disk, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]Disk, len(f.disks))
	copy(out, f.disks)
	return out, nil
}

type fakeRunner struct {
	mu         sync.Mutex
	ran        []Command
	calls      int
	failOnCall int
	failErr    error
	onRun      func()
}

func (f *fakeRunner) Run(_ context.Context, cmd Command) ([]byte, error) {
	if f.onRun != nil {
		f.onRun()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.ran = append(f.ran, cmd)
	if f.failOnCall > 0 && f.calls == f.failOnCall {
		return nil, f.failErr
	}
	return nil, nil
}
