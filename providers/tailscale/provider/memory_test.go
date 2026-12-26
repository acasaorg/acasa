package provider

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"tailscale.com/tsnet"
	"tailscale.com/types/logger"
)

func TestTSNetMemory1_5_10Nodes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping multi-node tsnet memory measurement in -short mode")
	}
	env := startTestControl(t, nil)

	var nodes []*tsnet.Server
	t.Cleanup(func() {
		for _, n := range nodes {
			_ = n.Close()
		}
	})

	measure := func(label string) {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		rssKB := readVMRSSKB()
		t.Logf("nodes=%s HeapAlloc=%.1fMiB HeapInuse=%.1fMiB VmRSS=%.1fMiB",
			label,
			float64(ms.HeapAlloc)/(1<<20),
			float64(ms.HeapInuse)/(1<<20),
			float64(rssKB)/1024,
		)
	}

	measure("0 (baseline)")
	for _, target := range []int{1, 5, 10} {
		for len(nodes) < target {
			i := len(nodes) + 1
			srv := &tsnet.Server{
				Dir:        t.TempDir(),
				Hostname:   fmt.Sprintf("mem-node-%d", i),
				ControlURL: env.baseURL,
				Logf:       logger.Discard,
				UserLogf:   logger.Discard,
			}
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			_, err := srv.Up(ctx)
			cancel()
			if err != nil {
				_ = srv.Close()
				t.Fatalf("node %d Up: %v", i, err)
			}
			nodes = append(nodes, srv)
		}
		measure(strconv.Itoa(target))
	}
}

func readVMRSSKB() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				v, err := strconv.ParseInt(fields[1], 10, 64)
				if err == nil {
					return v
				}
			}
		}
	}
	return 0
}
