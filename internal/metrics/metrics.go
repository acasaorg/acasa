// Package metrics measures how busy the server is. The numbers never leave it.
package metrics

import (
	"context"
	"database/sql"
	"log/slog"
	"math"
	"path/filepath"
	"time"

	"github.com/acasaorg/acasa/db"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/live"
	"github.com/acasaorg/acasa/internal/metrics/store"
)

// Value names one number in a Sample.
type Value int

// The numbers. Sizes are in bytes and speeds in bytes per second.
const (
	CPU         Value = iota // 0 to 100, for all cores together
	Temperature              // of the processor, in °C
	MemoryUsed
	MemoryTotal
	DiskUsed // of the disk with acasa's own data
	DiskTotal
	DiskRead // of all disks
	DiskWritten
	NetworkReceived // of all network cards
	NetworkSent
	count
)

// Sample is one measurement, or the average of a stretch of time that began at
// At. What the server can't measure is NaN.
type Sample struct {
	At     time.Time
	Values [count]float64
}

const (
	every    = 2 * time.Second
	short    = 60  // seconds in a short stretch
	long     = 900 // and in a long one
	keptFor  = 48 * time.Hour
	keptLong = 90 * 24 * time.Hour
	// A wrong clock must not delete the past. So nothing is deleted until the
	// clock has run without a jump for this long.
	trustClock = time.Hour
	smallJump  = time.Minute
)

// Service measures and remembers.
type Service struct {
	hub    *live.Hub
	source source       // only Run uses it
	db     *database.DB // nil when it can't be opened. Then only the live numbers work
}

// New keeps the measurements in the file at path.
func New(ctx context.Context, path string, hub *live.Hub) *Service {
	s := &Service{hub: hub, source: source{proc: "/proc", sys: "/sys", folder: filepath.Dir(path)}}
	var err error
	if s.db, err = database.OpenReplaceable(ctx, path, db.Metrics()); err != nil {
		slog.Error("the past measurements are not available", "path", path, "error", err)
	}
	return s
}

// Run measures until ctx ends.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	var sum average
	var clock clock
	begun := time.Now()
	for {
		now := time.Now()
		clock.see(now.Round(0), now.Sub(begun)) // Round takes out the clock that Sub uses
		sample := s.source.read(now)
		s.hub.Publish(live.Event{Key: "metrics", Data: sample, Keep: true})
		if start := now.Truncate(short * time.Second); !start.Equal(sum.start) {
			s.remember(ctx, sum.sample(), clock.isSteady())
			sum = average{start: start}
		}
		sum.add(sample)
		select {
		case <-tick.C:
		case <-ctx.Done():
			return
		}
	}
}

// Close closes the file. Run must have ended.
func (s *Service) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// clock notices when somebody, or the time server, sets the time.
type clock struct {
	shown  time.Time     // the time of day at the last look
	ran    time.Duration // and how long acasad had run, which nobody can set
	steady time.Duration // where the last jump was
}

func (c *clock) see(shown time.Time, ran time.Duration) {
	if c.shown.IsZero() || (shown.Sub(c.shown)-(ran-c.ran)).Abs() > smallJump {
		c.steady = ran
	}
	c.shown, c.ran = shown, ran
}

func (c *clock) isSteady() bool { return c.ran-c.steady >= trustClock }

// average adds up samples. The missing ones don't count as 0.
type average struct {
	start time.Time
	sum   [count]float64
	n     [count]float64
}

func (a *average) add(s Sample) {
	for i, v := range s.Values {
		if !math.IsNaN(v) {
			a.sum[i] += v
			a.n[i]++
		}
	}
}

func (a *average) sample() Sample {
	out := Sample{At: a.start}
	for i := range out.Values {
		out.Values[i] = a.sum[i] / a.n[i] // 0/0 is NaN
	}
	return out
}

// remember saves a finished minute, and makes longer stretches out of old ones.
func (s *Service) remember(ctx context.Context, minute Sample, deleteOld bool) {
	if s.db == nil || minute.At.IsZero() {
		return
	}
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		q := store.New(tx)
		if err := save(ctx, q, short, minute); err != nil {
			return err
		}
		// Again for every minute, so nothing is missing after a restart.
		quarter := minute.At.Truncate(long * time.Second)
		rows, err := list(ctx, q, short, long, quarter, quarter.Add((long-1)*time.Second))
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err := save(ctx, q, long, row); err != nil {
				return err
			}
		}
		if !deleteOld {
			return nil
		}
		for seconds, kept := range map[int64]time.Duration{short: keptFor, long: keptLong} {
			// What is in the future comes from a clock that was wrong.
			keep := store.DeleteSamplesOutsideParams{Seconds: seconds, Since: minute.At.Add(-kept).Unix(), Until: minute.At.Unix()}
			if err := q.DeleteSamplesOutside(ctx, keep); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && ctx.Err() == nil {
		slog.Warn("a measurement can't be saved", "error", err)
	}
}

func save(ctx context.Context, q *store.Queries, seconds int64, s Sample) error {
	v := func(i Value) sql.NullFloat64 {
		return sql.NullFloat64{Float64: s.Values[i], Valid: !math.IsNaN(s.Values[i])}
	}
	return q.SaveSample(ctx, store.SaveSampleParams{
		Seconds: seconds, At: s.At.Unix(), Cpu: v(CPU), Temperature: v(Temperature), MemoryUsed: v(MemoryUsed), MemoryTotal: v(MemoryTotal),
		DiskUsed: v(DiskUsed), DiskTotal: v(DiskTotal), DiskRead: v(DiskRead), DiskWritten: v(DiskWritten),
		NetworkReceived: v(NetworkReceived), NetworkSent: v(NetworkSent),
	})
}

func list(ctx context.Context, q *store.Queries, seconds, step int64, since, until time.Time) ([]Sample, error) {
	rows, err := q.ListSamples(ctx, store.ListSamplesParams{Step: step, Seconds: seconds, Since: since.Unix(), Until: until.Unix()})
	if err != nil {
		return nil, err
	}
	out := make([]Sample, len(rows))
	for i, r := range rows {
		out[i].At = time.Unix(r.Start, 0)
		for j, v := range [count]sql.NullFloat64{
			r.Cpu, r.Temperature, r.MemoryUsed, r.MemoryTotal, r.DiskUsed, r.DiskTotal, r.DiskRead, r.DiskWritten, r.NetworkReceived, r.NetworkSent,
		} {
			if out[i].Values[j] = v.Float64; !v.Valid {
				out[i].Values[j] = math.NaN()
			}
		}
	}
	return out, nil
}

// Past returns the time since then in at most about 400 steps, oldest first. A
// step without a sample is left out: the server was off.
func (s *Service) Past(ctx context.Context, back time.Duration) (step time.Duration, samples []Sample, err error) {
	seconds := int64(short)
	if back > keptFor {
		seconds = long
	}
	size := max(seconds, (int64(back.Seconds())/400+seconds-1)/seconds*seconds)
	step = time.Duration(size) * time.Second
	if s.db == nil {
		return step, nil, nil
	}
	now := time.Now()
	samples, err = list(ctx, store.New(s.db.Read()), seconds, size, now.Add(-back), now)
	return step, samples, err
}
