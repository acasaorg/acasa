package metrics

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/metrics/store"
)

// server is a recorded /proc and /sys.
type server struct {
	t    *testing.T
	root string
}

func (s server) write(name, text string) {
	s.t.Helper()
	path := filepath.Join(s.root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

// record writes how the counters stand. One step is 100 ticks, one second, of
// one core.
func (s server) record(user, idle, sectors, bytes int) {
	s.write("proc/stat", fmt.Sprintf("cpu  %d 0 0 %d 0 0 0 0 0 0\ncpu0 %d 0 0 %d 0 0 0 0 0 0\n", user, idle, user, idle))
	s.write("proc/meminfo", "MemTotal:       8000 kB\nMemFree:        1000 kB\nMemAvailable:   6000 kB\n")
	s.write("proc/diskstats", fmt.Sprintf(`   8       0 sda 1 0 %d 1 1 0 %d 1 0 1 1
   8       1 sda1 1 0 %d 1 1 0 %d 1 0 1 1
 253       0 dm-0 1 0 %d 1 1 0 %d 1 0 1 1
`, sectors, 2*sectors, sectors, 2*sectors, sectors, 2*sectors))
	line := " %d 1 0 0 0 0 0 0 %d 1 0 0 0 0 0 0\n"
	s.write("proc/net/dev", "Inter-|   Receive                                                |  Transmit\n"+
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"+
		"  eth0:"+fmt.Sprintf(line, bytes, 3*bytes)+"docker0:"+fmt.Sprintf(line, bytes, bytes)+"    lo:"+fmt.Sprintf(line, bytes, bytes))
}

func recorded(t *testing.T) (server, *source) {
	s := server{t: t, root: t.TempDir()}
	s.record(1000, 9000, 100, 1000)
	s.write("sys/block/sda/device/model", "disk")
	s.write("sys/block/dm-0/size", "1")
	s.write("sys/class/net/eth0/device/vendor", "card")
	s.write("sys/class/net/docker0/mtu", "1500")
	s.write("sys/class/hwmon/hwmon0/name", "nvme\n")
	s.write("sys/class/hwmon/hwmon0/temp1_input", "90000\n")
	s.write("sys/class/hwmon/hwmon1/name", "k10temp\n")
	s.write("sys/class/hwmon/hwmon1/temp1_input", "41500\n")
	s.write("sys/class/hwmon/hwmon1/temp3_input", "52000\n")
	return s, &source{proc: filepath.Join(s.root, "proc"), sys: filepath.Join(s.root, "sys"), folder: s.root}
}

func want(t *testing.T, got Sample, values map[Value]float64) {
	t.Helper()
	for i, w := range values {
		if g := got.Values[i]; g != w && !(math.IsNaN(g) && math.IsNaN(w)) {
			t.Errorf("value %d is %v, want %v", i, g, w)
		}
	}
}

var missing = math.NaN()

func TestReading(t *testing.T) {
	s, src := recorded(t)
	start := time.Now()
	want(t, src.read(start), map[Value]float64{ // the use is only known the second time
		CPU: missing, DiskRead: missing, NetworkSent: missing, MemoryTotal: 8000 * 1024, MemoryUsed: 2000 * 1024, Temperature: 52,
	})
	s.record(1050, 9150, 110, 1500)
	got := src.read(start.Add(2 * time.Second))
	want(t, got, map[Value]float64{ // only real devices count
		CPU: 25, DiskRead: 2560, DiskWritten: 5120, NetworkReceived: 250, NetworkSent: 750,
	})
	if got.Values[DiskTotal] <= got.Values[DiskUsed] || got.Values[DiskUsed] <= 0 {
		t.Errorf("the disk holds %v of %v", got.Values[DiskUsed], got.Values[DiskTotal])
	}
	s.record(1050, 9250, 0, 1500) // another disk
	want(t, src.read(start.Add(4*time.Second)), map[Value]float64{CPU: 0, DiskRead: missing, DiskWritten: missing, NetworkSent: 0})
	s.record(1050, 9250, 10, 1500)
	s.write("sys/class/net/docker0/device/vendor", "a card that appears, with an old counter")
	want(t, src.read(start.Add(6*time.Second)), map[Value]float64{DiskRead: 2560, NetworkReceived: 0, NetworkSent: 0})
}

func TestWhatIsMissingIsLeftOut(t *testing.T) {
	for _, gone := range []string{"proc/stat", "proc/meminfo", "proc/diskstats", "proc/net/dev", "sys/class/hwmon", "proc", "sys"} {
		s, src := recorded(t)
		if err := os.RemoveAll(filepath.Join(s.root, gone)); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		src.read(now)
		got := src.read(now.Add(time.Second))
		if gone == "sys" { // like in a container: there are cards and disks, but none is known to be real
			want(t, got, map[Value]float64{DiskRead: missing, DiskWritten: missing, NetworkReceived: missing, NetworkSent: missing})
		}
		n := 0
		for _, v := range got.Values {
			if !math.IsNaN(v) {
				n++
			}
		}
		if n < 2 || n == int(count) {
			t.Errorf("without %s, %d of %d values are left", gone, n, count)
		}
	}
}

func TestAverage(t *testing.T) {
	a := average{start: time.Unix(60, 0)}
	for _, v := range []float64{10, missing, 30} {
		s := Sample{}
		for i := range s.Values {
			s.Values[i] = missing
		}
		s.Values[CPU] = v
		a.add(s)
	}
	want(t, a.sample(), map[Value]float64{CPU: 20, Temperature: missing})
}

func flat(at time.Time, v float64) Sample {
	s := Sample{At: at}
	for i := range s.Values {
		s.Values[i] = v
	}
	s.Values[Temperature] = missing
	return s
}

func open(t *testing.T, path string) *Service {
	t.Helper()
	s := New(t.Context(), path, &live.Hub{})
	if s.db == nil {
		t.Fatal("no database")
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestThePast(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "metrics.db"))
	now := time.Now().Truncate(long * time.Second)
	for i := range 30 { // half an hour, and the server was off before
		s.remember(t.Context(), flat(now.Add(time.Duration(i-30)*time.Minute), float64(i)), true)
	}
	step, minutes, err := s.Past(t.Context(), time.Hour)
	if err != nil || step != time.Minute || len(minutes) != 30 {
		t.Fatalf("%v, %d samples, %v", step, len(minutes), err)
	}
	want(t, minutes[29], map[Value]float64{CPU: 29, NetworkSent: 29, Temperature: missing})

	step, quarters, err := s.Past(t.Context(), 3*24*time.Hour)
	if err != nil || step != 15*time.Minute || len(quarters) != 2 || !quarters[0].At.Equal(now.Add(-30*time.Minute)) {
		t.Fatalf("%v, %v, %v", step, quarters, err)
	}
	want(t, quarters[0], map[Value]float64{CPU: 7, Temperature: missing})
	want(t, quarters[1], map[Value]float64{CPU: 22})

	for _, back := range []time.Duration{24 * time.Hour, 7 * 24 * time.Hour, keptLong} {
		step, _, err := s.Past(t.Context(), back)
		if n := back / step; err != nil || n > 400 || n < 100 {
			t.Errorf("%v back: %d steps of %v, %v", back, n, step, err)
		}
	}
}

func TestOldSamplesAreDeleted(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "metrics.db"))
	now := time.Now().Truncate(long * time.Second)
	for _, ago := range []time.Duration{keptLong + time.Hour, keptFor + time.Hour, 0} {
		s.remember(t.Context(), flat(now.Add(-ago), 1), true)
	}
	rows := map[int64]int{}
	for _, seconds := range []int64{short, long} {
		list, err := store.New(s.db.Read()).ListSamples(t.Context(), store.ListSamplesParams{Step: seconds, Seconds: seconds, Until: math.MaxInt64})
		if err != nil {
			t.Fatal(err)
		}
		rows[seconds] = len(list)
	}
	if rows[short] != 1 || rows[long] != 2 {
		t.Errorf("got %v", rows)
	}
}

// The clock is a year ahead for a minute, and right again afterwards.
func TestAWrongClock(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "metrics.db"))
	now := time.Now().Truncate(long * time.Second)
	for i := range 30 {
		s.remember(t.Context(), flat(now.Add(time.Duration(i-30)*time.Minute), 1), true)
	}
	s.remember(t.Context(), flat(now.AddDate(1, 0, 0), 1000), false) // what Run says after a jump
	s.remember(t.Context(), flat(now.Add(-2*time.Minute), 1), false)
	if _, quarters, err := s.Past(t.Context(), 3*24*time.Hour); err != nil || len(quarters) != 2 || quarters[1].Values[CPU] != 1 {
		t.Errorf("the wrong minute is in %v, %v", quarters, err)
	}
	if _, list, err := s.Past(t.Context(), time.Hour); err != nil || len(list) != 30 {
		t.Errorf("%d minutes, %v", len(list), err)
	}
	s.remember(t.Context(), flat(now.Add(-time.Minute), 1), true)
	var future int
	err := s.db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM samples WHERE at > ?", now.Unix()).Scan(&future)
	if err != nil || future != 0 {
		t.Errorf("%d samples from the future stay, %v", future, err)
	}
}

func TestTheClockIsTrustedLater(t *testing.T) {
	day := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var c clock
	for _, step := range []struct {
		shown  time.Time
		ran    time.Duration
		steady bool
	}{
		{day, 0, false},
		{day.Add(59 * time.Minute), 59 * time.Minute, false},
		{day.Add(61 * time.Minute), 61 * time.Minute, true},
		{day.AddDate(1, 0, 0), 62 * time.Minute, false},
		{day.Add(63 * time.Minute), 63 * time.Minute, false},
		{day.Add(63*time.Minute + 2*time.Second), 63 * time.Minute, false}, // corrected a little
		{day.Add(123 * time.Minute), 123 * time.Minute, true},
	} {
		if c.see(step.shown, step.ran); c.isSteady() != step.steady {
			t.Errorf("after %v at %v: %v", step.ran, step.shown, c.isSteady())
		}
	}
}

// Run itself must wait too, before it deletes anything.
func TestRunTrustsTheClockAfterAnHour(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	synctest.Test(t, func(t *testing.T) {
		s := open(t, path)
		s.source = source{proc: "/missing", sys: "/missing", folder: "/missing"}
		old := time.Now().Add(-keptLong - time.Hour).Truncate(long * time.Second)
		s.remember(t.Context(), flat(old, 1), false)
		is := func(want int) {
			t.Helper()
			var n int
			err := s.db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM samples WHERE at <= ?", old.Unix()).Scan(&n)
			if err != nil || n != want {
				t.Errorf("%d old samples, want %d, %v", n, want, err)
			}
		}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() { s.Run(ctx); close(done) }()
		time.Sleep(trustClock - 2*time.Minute)
		synctest.Wait()
		is(2) // the minute and its quarter
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		is(0)
		stop()
		<-done
	})
}

func TestTheRealFileOpensAgain(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s := open(t, path)
	s.remember(t.Context(), flat(time.Now().Truncate(time.Minute), 1), true)
	_ = s.Close()
	if _, list, err := open(t, path).Past(t.Context(), time.Hour); err != nil || len(list) != 1 {
		t.Errorf("got %v, %v", list, err)
	}
}

func TestADamagedFileIsReplaced(t *testing.T) {
	path := filepath.Join(t.TempDir(), "metrics.db")
	s := open(t, path)
	s.remember(t.Context(), flat(time.Now().Truncate(time.Minute), 1), true)
	_ = s.Close()
	if err := os.WriteFile(path, []byte("this is no database, but long enough to look like one"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := open(t, path)
	if _, list, err := again.Past(t.Context(), time.Hour); err != nil || len(list) != 0 {
		t.Errorf("got %v, %v", list, err)
	}
	if _, err := os.Stat(path + ".old"); err != nil {
		t.Error(err)
	}
}

func TestWithoutAFileTheLiveNumbersWork(t *testing.T) {
	var hub live.Hub
	s := New(t.Context(), filepath.Join(t.TempDir(), "missing", "metrics.db"), &hub)
	reader := hub.Read("ana", true)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	events, _, err := reader.Next(t.Context())
	stop()
	<-done
	if err != nil || len(events) != 1 || events[0].Data.(Sample).At.IsZero() {
		t.Errorf("got %v, %v", events, err)
	}
	if _, list, err := s.Past(t.Context(), time.Hour); err != nil || len(list) != 0 {
		t.Errorf("got %v, %v", list, err)
	}
}

// The limit is 1% of one core for everything. One measurement every 2 seconds
// may take 20 ms at most, and should stay far below.
func BenchmarkMeasure(b *testing.B) {
	src := source{proc: "/proc", sys: "/sys", folder: b.TempDir()}
	for b.Loop() {
		src.read(time.Now())
	}
}
