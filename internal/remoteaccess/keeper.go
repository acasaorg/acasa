package remoteaccess

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"net/url"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	// Home is the publication of acasa itself. It has the usual port.
	Home = "acasa"

	lookEvery   = 15 * time.Second // also when nobody says that something has changed
	tryAgain    = 30 * time.Second // after something that failed
	lastGoodbye = 5 * time.Second

	// CodeNotApproved says that the program wants something else than acasad: an
	// admin has to give the password again.
	CodeNotApproved = "remote_not_approved"
)

// KeeperOptions configure a Keeper.
type KeeperOptions struct {
	// Sockets is the folder in which systemd opens the sockets of the programs.
	Sockets string
	// Fronts is a folder of acasad. The programs send their visitors to sockets there.
	Fronts string
	// Ways are all things that people may reach now. Home has to be one of them.
	Ways func(context.Context) ([]Way, error)
}

// Keeper is the Connector of a real server. It brings the program of one provider to
// what the admin wants, after each start of that program or of acasad, and soon after
// the apps change. It never ends a connection only because acasad stops.
type Keeper struct {
	KeeperOptions
	look, again time.Duration // shorter in a test

	mu      sync.Mutex // one change at a time
	stop    func(goodbye bool)
	kick    chan struct{}
	closing sync.WaitGroup // requests through fronts that are closed
}

// NewKeeper returns a Keeper that does nothing until Connect.
func NewKeeper(o KeeperOptions) *Keeper {
	return &Keeper{KeeperOptions: o, look: lookEvery, again: tryAgain, kick: make(chan struct{}, 1)}
}

// SocketOf is where the program of a provider listens.
func (k *Keeper) SocketOf(provider string) string {
	return filepath.Join(k.Sockets, "acasa-"+provider+".sock")
}

// lookNow makes the Keeper compare at once.
func (k *Keeper) lookNow() {
	select {
	case k.kick <- struct{}{}:
	default: // it does anyway
	}
}

// Connect implements Connector. It returns at once, and onChange says how it goes.
// The key is only in memory, until the server has joined.
func (k *Keeper) Connect(_ context.Context, cfg PersistedConfig, key string, onChange func(LiveRuntimeState)) (LiveRuntimeState, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.endLocked(true)
	ctx, cancel := context.WithCancel(context.Background()) //nolint:gosec // it outlives the request, and Disconnect or Close ends it
	ended := make(chan struct{})
	goodbye := false
	k.stop = func(say bool) {
		goodbye = say
		cancel()
		<-ended
	}
	t := &task{Keeper: k, cfg: cfg, key: key, say: onChange, done: map[string]published{}, fronts: map[string]*front{}}
	go func() {
		defer close(ended)
		defer t.closeFronts()
		t.run(ctx, func() bool { return goodbye })
	}()
	return LiveRuntimeState{State: StateConnecting, Addresses: []Address{}}, nil
}

// Disconnect implements Connector. The program gets the chance to say goodbye, but
// what really ends the connection is that acasa-hostd turns the program off.
func (k *Keeper) Disconnect(context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.endLocked(true)
	return nil
}

// Close implements Connector. The program stays connected without acasad.
func (k *Keeper) Close() error {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.endLocked(false)
	k.closing.Wait()
	return nil
}

func (k *Keeper) endLocked(goodbye bool) {
	if k.stop != nil {
		k.stop(goodbye)
		k.stop = nil
	}
}

// task is the work for one choice of an admin.
type task struct {
	*Keeper
	cfg PersistedConfig
	key string
	say func(LiveRuntimeState)

	said      LiveRuntimeState
	nextTry   time.Time            // for Connect
	refusedAs string               // why the program didn't even try
	refusals  int                  // one after the other
	lostAt    time.Time            // since when the program doesn't answer
	done      map[string]published // what it has been told
	fronts    map[string]*front
}

type published struct {
	generation uint64 // of the connection to the program
	port       uint32
	nextTry    time.Time // only after a failure
}

func (t *task) run(ctx context.Context, goodbye func() bool) {
	m := t.open(ctx)
	if m == nil {
		return
	}
	defer func() {
		if goodbye() {
			ctx, cancel := context.WithTimeout(context.Background(), lastGoodbye)
			defer cancel()
			if err := m.Disconnect(ctx); err != nil {
				slog.Info("the program for remote access ends without a goodbye", "error", err)
			}
		}
		_ = m.Close()
	}()
	tick := time.NewTicker(t.look)
	defer tick.Stop()
	for {
		t.compare(ctx, m)
		select {
		case <-ctx.Done():
			return
		case <-t.kick:
		case <-tick.C:
		}
	}
}

// open waits for the program. systemd may still be starting it.
func (t *task) open(ctx context.Context) *Manager {
	for wait := 250 * time.Millisecond; ; wait = min(2*wait, t.again) {
		m, err := Open(ctx, Config{
			Provider: t.cfg.Provider, SocketPath: t.SocketOf(t.cfg.Provider),
			OnStatus: func(StatusSnapshot) { t.lookNow() },
		})
		if err == nil {
			return m
		}
		if ctx.Err() != nil {
			return nil
		}
		if wait > 4*time.Second {
			slog.Warn("the program for remote access doesn't answer", "provider", t.cfg.Provider, "error", err)
			t.tell(LiveRuntimeState{State: StateError, ErrorCode: ErrProviderSocketMissing.Code})
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}

// compare does the next step. Everything that it starts ends in another status, and
// that brings it back.
func (t *task) compare(ctx context.Context, m *Manager) {
	now, generation := m.now()
	switch {
	case !now.Connected: // the Manager tries again by itself
		t.nextTry, t.refusedAs, t.refusals = time.Time{}, "", 0
	case now.State == v1alpha1.State_STATE_OFF, now.State == v1alpha1.State_STATE_FAILED:
		t.connect(ctx, m)
		if t.refusedAs == "" && now.State == v1alpha1.State_STATE_OFF {
			now.State = v1alpha1.State_STATE_WORKING
		}
	case now.State == v1alpha1.State_STATE_READY:
		t.key, t.refusedAs = "", "" // it has joined
		t.publish(ctx, m, now, generation)
		now, _ = m.now()
	}
	state := t.seen(now)
	if now.Connected {
		t.lostAt = time.Time{}
	} else if t.lostAt.IsZero() {
		t.lostAt = time.Now()
	} else if time.Since(t.lostAt) >= t.look { // longer than a start takes
		state = LiveRuntimeState{State: StateError, ErrorCode: ErrProviderSocketMissing.Code}
	}
	if t.refusedAs != "" {
		state = LiveRuntimeState{State: StateError, ErrorCode: t.refusedAs}
	}
	t.tell(state)
}

func (t *task) connect(ctx context.Context, m *Manager) {
	if time.Now().Before(t.nextTry) {
		return
	}
	t.nextTry = time.Now().Add(t.again)
	settings := map[string]any{"hostname": t.cfg.Hostname}
	if t.key != "" {
		settings["auth_key"] = t.key
	}
	switch t.cfg.Provider {
	case ProviderTailscale:
		settings["use_services"] = t.cfg.UseServices
		if len(t.cfg.AdvertiseTags) > 0 {
			settings["advertise_tags"] = t.cfg.AdvertiseTags
		}
	case ProviderHeadscale:
		settings["control_url"] = t.cfg.ControlURL
	}
	text, err := json.Marshal(settings)
	if err == nil {
		err = m.Connect(ctx, string(text))
	}
	switch code := status.Code(err); {
	case err == nil:
		t.refusedAs, t.refusals = "", 0
	case code == codes.PermissionDenied:
		// The first time, it can be the program from before. systemd is about to stop it.
		if t.refusals++; t.refusals > 1 {
			t.refusedAs = CodeNotApproved
			break
		}
		t.nextTry = time.Now().Add(t.look / 5)
		time.AfterFunc(t.look/5, t.lookNow)
	case code == codes.InvalidArgument:
		t.refusedAs = CodeUnknown
	}
	if err != nil && ctx.Err() == nil { // never with the settings, which have the key
		slog.Warn("the program for remote access doesn't connect", "provider", t.cfg.Provider, "code", status.Code(err))
	}
}

// publish opens what is missing and closes what is too much. One that fails doesn't
// hold up the others.
func (t *task) publish(ctx context.Context, m *Manager, now StatusSnapshot, generation uint64) {
	ways, err := t.Ways(ctx)
	if err != nil {
		slog.Warn("nobody knows which apps there are, so remote access stays as it is", "error", err)
		return
	}
	wanted := map[string]bool{}
	for _, way := range ways {
		id := way.ID
		wanted[id] = true
		failed := slices.ContainsFunc(now.Publications, func(p PublicationStatus) bool {
			return p.ID == id && p.State == v1alpha1.State_STATE_FAILED
		})
		if d, ok := t.done[id]; ok && d.generation == generation && d.port == way.Port && !failed {
			continue
		} else if ok && time.Now().Before(d.nextTry) {
			continue
		}
		if err := t.publishOne(ctx, m, way); err != nil {
			slog.Warn("something can't be reached from outside yet", "what", id, "code", status.Code(err))
			t.done[id] = published{nextTry: time.Now().Add(t.again)}
			continue
		}
		t.done[id] = published{generation: generation, port: way.Port}
	}
	gone := slices.Collect(maps.Keys(t.done))
	for _, p := range now.Publications { // also from before acasad started again
		gone = append(gone, p.ID)
	}
	slices.Sort(gone)
	for _, id := range slices.Compact(gone) {
		if wanted[id] {
			continue
		}
		if err := m.Unpublish(ctx, id); err != nil {
			slog.Warn("something may still be reachable from outside", "what", id, "code", status.Code(err))
			continue // the next look tries again. Below, its front closes
		}
		delete(t.done, id)
	}
	for id, f := range t.fronts {
		if !wanted[id] {
			t.closeFront(f)
			delete(t.fronts, id)
		}
	}
}

func (t *task) publishOne(ctx context.Context, m *Manager, way Way) error {
	f := t.fronts[way.ID]
	if f == nil {
		var err error
		if f, err = openFront(ctx, t.Fronts, m, way); err != nil {
			return err
		}
		t.fronts[way.ID] = f
	}
	return m.Publish(ctx, PublishSpec{
		ID: way.ID, Name: way.Name, Port: way.Port, Target: f.path,
		Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	})
}

func (t *task) closeFronts() {
	for _, f := range t.fronts {
		t.closeFront(f)
	}
}

func (t *task) closeFront(f *front) {
	f.close()
	t.closing.Go(func() { <-f.ended })
}

// seen is what a person reads. Only the address of acasa counts, because its store
// opens the apps.
func (t *task) seen(now StatusSnapshot) LiveRuntimeState {
	out := LiveRuntimeState{ActionURL: now.ActionURL, ErrorCode: now.ErrorCode}
	switch now.State {
	case v1alpha1.State_STATE_NEEDS_ADMIN:
		out.State = StateNeedsAdmin
	case v1alpha1.State_STATE_FAILED:
		out.State = StateError
	case v1alpha1.State_STATE_READY:
		out.State = StateConnecting // until people can really open it
		for _, p := range now.Publications {
			if p.ID != Home {
				continue
			}
			if p.State == v1alpha1.State_STATE_FAILED {
				out.State, out.ErrorCode = StateError, p.ErrorCode
			}
			for _, u := range p.URLs {
				out.State = StateConnected
				out.Addresses = append(out.Addresses, Address{Label: labelOf(t.cfg.Provider), URL: u, Kind: "private"})
			}
		}
	default:
		out.State = StateConnecting
	}
	return out
}

func (t *task) tell(state LiveRuntimeState) {
	if reflect.DeepEqual(state, t.said) || t.say == nil {
		return
	}
	t.said = state
	t.say(state)
}

func labelOf(provider string) string {
	if provider == ProviderHeadscale {
		return "Headscale"
	}
	return "Tailscale"
}

// addressOf returns the one address of a publication.
func addressOf(now StatusSnapshot, id string) *url.URL {
	for _, p := range now.Publications {
		if p.ID != id || len(p.URLs) == 0 {
			continue
		}
		if u, err := url.Parse(p.URLs[0]); err == nil && u.Host != "" && !strings.Contains(u.Host, "@") {
			return u
		}
	}
	return nil
}
