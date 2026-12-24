package accounts

import (
	"context"
	"crypto/rand"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/password"
)

const (
	freeAttempts = 5
	firstWait    = time.Minute
	longestWait  = 15 * time.Minute
	// maxCounters limits the memory that somebody can fill with invented names.
	maxCounters = 10_000

	// Each check takes 64 MB of memory.
	checksAtOnce = 2
	// One address can't fill the line for everybody.
	checksPerAddress = 2
	queueTime        = 10 * time.Second
)

// guard slows down guessing. It counts for each address and name, so nobody can
// lock out somebody else. It counts whole addresses, also with IPv6: at home,
// all devices share the first half of theirs. Who changes their address all the
// time isn't slowed down, and only a good password helps against that.
type guard struct {
	now    func() time.Time
	nobody string // a hash that no password matches
	slots  chan struct{}

	mu       sync.Mutex
	counters map[attempt]counter
	checking map[string]int // by address
}

type attempt struct{ address, name string }

type counter struct {
	wrong int
	until time.Time // no attempt before this
	last  time.Time
}

func newGuard(now func() time.Time) *guard {
	// Checking it for a name that doesn't exist takes as long as a real check,
	// so the time gives nothing away.
	nobody, err := password.Hash(rand.Text())
	if err != nil {
		panic(err) // 26 random characters are a good password
	}
	return &guard{now: now, nobody: nobody, slots: make(chan struct{}, checksAtOnce), counters: map[attempt]counter{}, checking: map[string]int{}}
}

// enter waits for a place to check or hash one password.
func (g *guard) enter(ctx context.Context, address string) (release func(), err error) {
	if !g.count(address, 1) {
		return nil, ErrBusy
	}
	defer func() {
		if err != nil {
			g.count(address, -1)
		}
	}()
	timeout := time.NewTimer(queueTime)
	defer timeout.Stop()
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots; g.count(address, -1) }, nil
	case <-timeout.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *guard) count(address string, change int) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := g.checking[address] + change
	if n > checksPerAddress {
		return false
	}
	if g.checking[address] = n; n == 0 {
		delete(g.checking, address)
	}
	return true
}

func (g *guard) wait(address, name string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(0, g.counters[attempt{address, name}].until.Sub(g.now()))
}

func (g *guard) wrong(address, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	key := attempt{address, name}
	if _, ok := g.counters[key]; !ok && len(g.counters) >= maxCounters {
		g.forget(now)
	}
	c := g.counters[key]
	c.wrong++
	c.last = now
	if c.wrong >= freeAttempts {
		wait := longestWait
		if n := c.wrong - freeAttempts; n < 4 {
			wait = min(wait, firstWait<<n)
		}
		c.until = now.Add(wait)
	}
	g.counters[key] = c
}

// forget makes room: first everything old, and if that isn't enough, any.
func (g *guard) forget(now time.Time) {
	for key, c := range g.counters {
		if now.Sub(c.last) > longestWait {
			delete(g.counters, key)
		}
	}
	for key := range g.counters {
		if len(g.counters) < maxCounters {
			return
		}
		delete(g.counters, key)
	}
}

func (g *guard) right(address, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.counters, attempt{address, name})
}
