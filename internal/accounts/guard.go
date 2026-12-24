package accounts

import (
	"context"
	"crypto/rand"
	"net/netip"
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
	queueTime    = 10 * time.Second
)

// guard slows down guessing. It counts for each address and name, so nobody can
// lock out somebody else.
type guard struct {
	now    func() time.Time
	nobody string // a hash that no password matches
	slots  chan struct{}

	mu       sync.Mutex
	counters map[attempt]counter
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
	return &guard{now: now, nobody: nobody, slots: make(chan struct{}, checksAtOnce), counters: map[attempt]counter{}}
}

// enter waits for a place to check or hash one password.
func (g *guard) enter(ctx context.Context) (release func(), err error) {
	timeout := time.NewTimer(queueTime)
	defer timeout.Stop()
	select {
	case g.slots <- struct{}{}:
		return func() { <-g.slots }, nil
	case <-timeout.C:
		return nil, ErrBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// network is the part of an address that belongs to one home: with IPv6,
// everybody has more addresses than anyone can count.
func network(address string) string {
	ip, err := netip.ParseAddr(address)
	if err != nil {
		return address
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is6() {
		if prefix, err := ip.Prefix(64); err == nil {
			return prefix.String()
		}
	}
	return ip.String()
}

func (g *guard) wait(address, name string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return max(0, g.counters[attempt{network(address), name}].until.Sub(g.now()))
}

func (g *guard) wrong(address, name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	key := attempt{network(address), name}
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
	delete(g.counters, attempt{network(address), name})
}
