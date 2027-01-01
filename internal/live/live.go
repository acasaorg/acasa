// Package live tells open browsers and apps what changed on the server.
package live

import (
	"context"
	"errors"
	"sync"
)

// maxWaiting is how many changes wait for one slow reader. After that, it is
// cheaper for the reader to ask for everything again.
const maxWaiting = 500

// ErrClosed says that the server is stopping.
var ErrClosed = errors.New("live: the server is stopping")

// Event says that something has a new state.
type Event struct {
	// Key names what changed. A newer event replaces one with the same key that a
	// reader hasn't read yet, so Data is the whole state and never a difference.
	Key  string
	Data any
	// Account may see the event, and so may every admin unless Private is set.
	Account string
	// Private restricts the event strictly to Account; admins do not see it
	// unless their own account matches Account.
	Private bool
	// Everybody may see it.
	Everybody bool
	// Keep gives the newest event with this key to everybody who starts reading
	// later, so that they don't wait for the next one.
	Keep bool
}

// Hub passes events on. The zero value is ready to use.
type Hub struct {
	mu      sync.Mutex
	closed  bool
	readers map[*Reader]struct{}
	kept    map[string]Event
}

// Reader is one open browser or app.
type Reader struct {
	hub     *Hub
	account string
	admin   bool

	// All of this belongs to hub.mu.
	waiting map[string]Event
	order   []string
	missed  bool
	wake    chan struct{} // holds one signal
}

// Publish never waits for a reader.
func (h *Hub) Publish(e Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if e.Keep {
		if h.kept == nil {
			h.kept = map[string]Event{}
		}
		h.kept[e.Key] = e
	}
	for r := range h.readers {
		if r.maySee(e) {
			r.add(e)
		}
	}
}

func (r *Reader) maySee(e Event) bool {
	own := e.Account != "" && e.Account == r.account
	return own || !e.Private && (r.admin || e.Everybody)
}

func (r *Reader) add(e Event) {
	if r.missed {
		return // it will ask for everything
	}
	if _, ok := r.waiting[e.Key]; !ok {
		r.order = append(r.order, e.Key)
	}
	r.waiting[e.Key] = e
	if len(r.order) > maxWaiting {
		r.clear()
		r.missed = true
	}
	r.signal()
}

func (r *Reader) signal() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Reader) clear() { r.waiting, r.order = map[string]Event{}, nil }

// Read starts reading what the account may see. Call Close at the end.
func (h *Hub) Read(account string, admin bool) *Reader {
	r := &Reader{hub: h, account: account, admin: admin, wake: make(chan struct{}, 1)}
	r.clear()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.readers == nil {
		h.readers = map[*Reader]struct{}{}
	}
	h.readers[r] = struct{}{}
	for _, e := range h.kept {
		if r.maySee(e) {
			r.add(e)
		}
	}
	return r
}

// Next waits for changes and returns them in their order. When missed is true,
// there were too many, and the reader has to ask for everything again.
func (r *Reader) Next(ctx context.Context) (events []Event, missed bool, err error) {
	for {
		events, missed, closed := r.take()
		switch {
		case closed:
			return nil, false, ErrClosed
		case missed || len(events) > 0:
			return events, missed, nil
		}
		select {
		case <-r.wake:
		case <-ctx.Done():
			return nil, false, ctx.Err()
		}
	}
}

func (r *Reader) take() (events []Event, missed, closed bool) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	for _, key := range r.order {
		events = append(events, r.waiting[key])
	}
	missed, r.missed = r.missed, false
	r.clear()
	return events, missed, r.hub.closed
}

// Close stops reading.
func (r *Reader) Close() {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	delete(r.hub.readers, r)
}

// Close ends every Next, also later ones, so that the server can stop.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for r := range h.readers {
		r.signal()
	}
}
