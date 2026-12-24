package metrics

import (
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/prometheus/procfs"
	"github.com/prometheus/procfs/blockdevice"
)

// source reads the state of the server. Everything that a server doesn't have
// is NaN, and the rest still counts.
type source struct {
	proc, sys string // /proc and /sys, or recorded ones in a test
	folder    string // on the disk whose free space matters

	before counters
}

// counters only grow. The difference between two readings is the use.
type counters struct {
	at           time.Time
	busy, total  float64            // seconds of the processor
	disks, cards map[string]traffic // by name
}

type traffic struct{ in, out float64 } // bytes

// rates adds up what each device did since before. A device that is new or was
// reset starts to count now. Without any, the answer is NaN.
func rates(before, after map[string]traffic, seconds float64) (in, out float64) {
	found := false
	for name, now := range after {
		if then, ok := before[name]; ok && now.in >= then.in && now.out >= then.out {
			found = true
			in += (now.in - then.in) / seconds
			out += (now.out - then.out) / seconds
		}
	}
	if !found {
		return math.NaN(), math.NaN()
	}
	return in, out
}

// read returns the use since the last call. The first call can't know it.
func (s *source) read(now time.Time) Sample {
	out := Sample{At: now}
	for i := range out.Values {
		out.Values[i] = math.NaN()
	}
	next := s.count(now)
	seconds := next.at.Sub(s.before.at).Seconds()
	if !s.before.at.IsZero() && seconds > 0 {
		if total := next.total - s.before.total; total > 0 {
			out.Values[CPU] = min(100, max(0, 100*(next.busy-s.before.busy)/total))
		}
		out.Values[DiskRead], out.Values[DiskWritten] = rates(s.before.disks, next.disks, seconds)
		out.Values[NetworkReceived], out.Values[NetworkSent] = rates(s.before.cards, next.cards, seconds)
	}
	s.before = next

	if fs, err := procfs.NewFS(s.proc); err == nil {
		if m, err := fs.Meminfo(); err == nil && m.MemTotalBytes != nil && m.MemAvailableBytes != nil {
			out.Values[MemoryTotal] = float64(*m.MemTotalBytes)
			out.Values[MemoryUsed] = float64(*m.MemTotalBytes) - float64(*m.MemAvailableBytes)
		}
	}
	var disk syscall.Statfs_t
	if err := syscall.Statfs(s.folder, &disk); err == nil && disk.Blocks > 0 {
		// Like df: what only root may still use counts as neither used nor free.
		size := float64(disk.Bsize)
		used := float64(disk.Blocks-disk.Bfree) * size
		out.Values[DiskUsed] = used
		out.Values[DiskTotal] = used + float64(disk.Bavail)*size
	}
	out.Values[Temperature] = s.temperature()
	return out
}

func (s *source) count(now time.Time) counters {
	c := counters{at: now, total: math.NaN(), busy: math.NaN(), disks: map[string]traffic{}, cards: map[string]traffic{}}
	if fs, err := procfs.NewFS(s.proc); err == nil {
		if stat, err := fs.Stat(); err == nil {
			t := stat.CPUTotal // guest time is a part of user time already
			c.busy = t.User + t.Nice + t.System + t.IRQ + t.SoftIRQ + t.Steal
			c.total = c.busy + t.Idle + t.Iowait
		}
		if cards, err := fs.NetDev(); err == nil {
			for name, card := range cards {
				if s.isHardware("class/net", name) {
					c.cards[name] = traffic{float64(card.RxBytes), float64(card.TxBytes)}
				}
			}
		}
	}
	if fs, err := blockdevice.NewFS(s.proc, s.sys); err == nil {
		if disks, err := fs.ProcDiskstats(); err == nil {
			for _, disk := range disks {
				if s.isHardware("block", disk.DeviceName) {
					const sector = 512 // always, for every disk
					c.disks[disk.DeviceName] = traffic{float64(disk.ReadSectors) * sector, float64(disk.WriteSectors) * sector}
				}
			}
		}
	}
	return c
}

// isHardware leaves out bridges, containers, partitions and RAID, which would
// count the same bytes again. Only real devices have this link.
func (s *source) isHardware(kind, name string) bool {
	_, err := os.Stat(filepath.Join(s.sys, kind, strings.ReplaceAll(name, "/", "!"), "device"))
	return err == nil
}

// The sensors inside processors: Intel, AMD, and the Raspberry Pi with others.
var processorSensors = map[string]bool{"coretemp": true, "k10temp": true, "zenpower": true, "cpu_thermal": true}

// temperature is the hottest value of the processor's own sensors.
func (s *source) temperature() float64 {
	hottest := math.NaN()
	sensors, _ := filepath.Glob(filepath.Join(s.sys, "class/hwmon/hwmon*")) // only a wrong pattern fails
	for _, sensor := range sensors {
		if !processorSensors[readText(filepath.Join(sensor, "name"))] {
			continue
		}
		values, _ := filepath.Glob(filepath.Join(sensor, "temp*_input"))
		for _, file := range values {
			t, err := strconv.ParseFloat(readText(file), 64)
			if t /= 1000; err == nil && t > 0 && t < 150 && !(t <= hottest) {
				hottest = t
			}
		}
	}
	return hottest
}

func readText(path string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // below /sys
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}
