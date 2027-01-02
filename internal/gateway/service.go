package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/database"
	"github.com/acasaorg/acasa/internal/gateway/store"
	"github.com/acasaorg/acasa/internal/service"
)

// The ports for apps. An app keeps the one that it got first.
const (
	firstPort = 8100
	lastPort  = 8999
)

const (
	retryPort  = 30 * time.Second // when another program has the port of an app
	stopWithin = 5 * time.Second  // for the visitors, when acasad stops
)

// State says whether people can open an app.
type State string

// The states of an app.
const (
	Open   State = "open"
	Closed State = "closed"  // its door, for example during an update
	NoPort State = "no_port" // another program has its port. acasad tries again
)

// App is an app that has a port.
type App struct {
	ID    string // its name in the catalogue
	Port  uint16
	State State
	Open  bool // whether the door is open in the database, even when State is NoPort
}

// Service remembers the apps, opens a port for each and knows who may use it.
// Whoever installs and updates apps calls Add, Open, Close and Remove, and never
// two of them at the same time for one app.
type Service struct {
	db     *database.DB
	read   *store.Queries
	people *accounts.Service
	gate   *Gateway
	acasa  netip.AddrPort // where acasa itself listens. The ports of apps are on the same address

	first, last uint16 // the ports for apps, others in a test

	retryPort, stopWithin time.Duration // shorter in a test

	ctx  context.Context // ends when acasad stops
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu            sync.Mutex
	ports         map[string]*port
	appPorts      map[string]uint16
	extraHosts    []string
	providerHosts map[string][]string // app+"\x00"+provider -> URLs/hosts
}

type port struct {
	stop  context.CancelFunc
	ended chan struct{}
	ours  atomic.Bool       // false while it waits for the port, which another program may have
	got   chan net.Listener // from Add, which doesn't wait for the next try
}

// NewService returns a Service without open ports. Apps listen wherever acasa
// does, so they never reach further than acasa itself.
func NewService(db *database.DB, people *accounts.Service, acasa netip.AddrPort) *Service {
	s := &Service{
		db: db, read: store.New(db.Read()), people: people, acasa: acasa,
		first: firstPort, last: lastPort, retryPort: retryPort, stopWithin: stopWithin,
		ports: map[string]*port{}, appPorts: map[string]uint16{}, providerHosts: map[string][]string{},
	}
	s.gate = New(Options{
		Authenticate: s.authenticate,
		SignIn:       s.signIn,
		AllowedHosts: s.allowedHosts,
		Sealer:       NewRandomSealer(),
	})
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s
}

// LoadSealKey loads (or atomically creates with 0600 permissions) the
// persistent cookie sealing key in acasad's private data directory.
func (s *Service) LoadSealKey(path string) error {
	sealer, err := LoadOrCreateSealKey(path)
	if err != nil {
		return err
	}
	s.gate.SetSealer(sealer)
	return nil
}

// SetPolicy configures per-app cookie sealing and allowed cross-origin rules.
func (s *Service) SetPolicy(app string, policy AppPolicy) {
	s.gate.SetPolicy(app, policy)
}

// SetExtraHosts registers admin-approved additional hostnames or host:port
// addresses (such as a custom domain or reverse proxy address).
func (s *Service) SetExtraHosts(hosts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extraHosts = slices.Clone(hosts)
}

// SetProviderHosts records the published URLs/hosts that provider uses for app.
// Those names are accepted only for requests arriving through that provider.
func (s *Service) SetProviderHosts(app, provider string, hosts []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := app + "\x00" + provider
	if len(hosts) == 0 {
		delete(s.providerHosts, key)
		return
	}
	s.providerHosts[key] = slices.Clone(hosts)
}

func (s *Service) write(ctx context.Context, fn func(*store.Queries) error) error {
	return s.db.Write(ctx, func(tx *sql.Tx) error { return fn(store.New(tx)) })
}

// Start opens the ports of all apps. A door that was closed when acasad stopped
// stays closed. Problems go to the log only, because acasa itself has to start.
//
// When ctx ends, the ports close at once, without waiting for Stop.
func (s *Service) Start(ctx context.Context) {
	context.AfterFunc(ctx, s.stop)
	rows, err := s.read.ListApps(ctx)
	if err != nil {
		slog.Error("the apps can't be read, so none is open", "error", err)
	}
	for _, row := range rows {
		target, err := netip.ParseAddrPort(row.Target)
		if err == nil {
			err = s.gate.Set(row.ID, target)
		}
		if err == nil && row.Open == 1 {
			err = s.gate.Open(row.ID)
		}
		if err != nil {
			slog.Error("an app can't be opened", "app", row.ID, "error", err)
			continue
		}
		s.startPort(row.ID, uint16(row.Port), nil) //nolint:gosec // only Add writes it
	}
}

// Stop closes all ports and waits for that. Who is inside has some seconds to finish.
func (s *Service) Stop() {
	s.stop()
	s.wg.Wait()
}

var goodID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// ErrNoPort means that other programs have all the ports for apps.
var ErrNoPort = errors.New("no port for an app is free")

// Add gives an app its port, or tells the gateway that a known app listens
// somewhere else now. The door of a new app is closed until Open. Another app that
// was there before is gone, and its door must not lead to this one.
func (s *Service) Add(ctx context.Context, app string, target netip.AddrPort) (App, error) {
	if !goodID.MatchString(app) {
		return App{}, fmt.Errorf("%q can't be the ID of an app", app)
	}
	if err := reachable(app, target); err != nil {
		return App{}, err
	}
	if p := target.Port(); p >= s.first && p <= s.last || p == s.acasa.Port() {
		return App{}, fmt.Errorf("the app %q can't be behind port %d, which belongs to acasa", app, p)
	}
	rows, err := s.read.ListApps(ctx)
	if err != nil {
		return App{}, err
	}
	for _, other := range rows {
		if other.ID != app && other.Target == target.String() {
			if err := s.Remove(ctx, other.ID, 0); err != nil {
				return App{}, err
			}
		}
	}
	row, err := s.read.GetApp(ctx, app)
	var ln net.Listener
	if errors.Is(err, sql.ErrNoRows) {
		row.Port, ln, err = s.freePort(ctx)
	} else if err == nil && row.Target == "" {
		// It was removed before. If its port is taken now, startPort keeps trying.
		ln, _ = s.listen(ctx, uint16(row.Port)) //nolint:gosec // from freePort
	}
	if err != nil {
		return App{}, err
	}
	err = s.write(ctx, func(q *store.Queries) error {
		return q.SaveApp(ctx, store.SaveAppParams{ID: app, Port: row.Port, Target: target.String()})
	})
	if err == nil {
		err = s.gate.Set(app, target)
	}
	if err != nil {
		if ln != nil {
			_ = ln.Close()
		}
		return App{}, err
	}
	s.startPort(app, uint16(row.Port), ln) //nolint:gosec // from freePort
	row.ID = app
	return s.toApp(row), nil
}

// freePort finds a port that no app ever had and that no other program uses.
func (s *Service) freePort(ctx context.Context) (int64, net.Listener, error) {
	taken, err := s.read.ListPorts(ctx)
	if err != nil {
		return 0, nil, err
	}
	for p := s.first; p <= s.last; p++ {
		if slices.Contains(taken, int64(p)) {
			continue
		}
		if ln, err := s.listen(ctx, p); err == nil {
			return int64(p), ln, nil
		}
	}
	return 0, nil, fmt.Errorf("%w, from %d to %d", ErrNoPort, s.first, s.last)
}

func (s *Service) listen(ctx context.Context, p uint16) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(ctx, "tcp", netip.AddrPortFrom(s.acasa.Addr(), p).String())
}

// startPort serves an app until its port is stopped. A known one just goes on, and
// tries at once if it still waits for its port.
func (s *Service) startPort(app string, number uint16, ln net.Listener) {
	s.mu.Lock()
	if p := s.ports[app]; p != nil {
		s.mu.Unlock()
		if p.ours.Load() {
			return
		}
		if ln, err := s.listen(s.ctx, number); err == nil {
			select {
			case p.got <- ln:
				p.ours.Store(true)
			case <-p.ended:
				_ = ln.Close()
			}
		}
		return
	}
	defer s.mu.Unlock()
	s.appPorts[app] = number
	ctx, stop := context.WithCancel(s.ctx)
	p := &port{stop: stop, ended: make(chan struct{}), got: make(chan net.Listener)}
	p.ours.Store(ln != nil)
	s.ports[app] = p
	s.wg.Go(func() {
		defer close(p.ended)
		defer stop()
		said := false
		for ctx.Err() == nil {
			var err error
			if ln == nil {
				ln, err = s.listen(ctx, number)
			}
			if err == nil {
				said = false
				p.ours.Store(true)
				err = s.serve(ctx, app, ln) // closes it
				p.ours.Store(false)
				ln = nil
			}
			if err != nil && ctx.Err() == nil {
				if !said {
					said = true
					slog.Error("the port of an app can't be used, so acasad keeps trying", "app", app, "port", number, "error", err)
				}
				select {
				case <-ctx.Done():
				case ln = <-p.got:
				case <-time.After(s.retryPort):
				}
			}
		}
		if ln != nil { // stopped before it began
			_ = ln.Close()
		}
	})
}

func (s *Service) serve(ctx context.Context, app string, ln net.Listener) error {
	ctx, stop := context.WithCancel(ctx)
	quiet := make(chan struct{})
	go func() {
		defer close(quiet)
		<-ctx.Done()
		if s.ctx.Err() == nil {
			return // only this port ends, and Remove has closed the door
		}
		// A video or a WebSocket would never end by itself.
		grace, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.stopWithin)
		defer cancel()
		if err := s.gate.Close(grace, app); err != nil {
			slog.Warn("an app isn't quiet, but acasad stops", "app", app, "error", err)
		}
	}()
	err := service.ServeHTTP(ctx, ln, s.gate.Handler(app))
	stop()
	<-quiet
	return err
}

// Open lets people in, for example after an update passed its check.
func (s *Service) Open(ctx context.Context, app string) error {
	if err := s.setDoor(ctx, app, 1); err != nil {
		return err
	}
	return s.gate.Open(app)
}

// Close keeps people out until Open, also when acasad restarts in between. Who is
// inside has this long to finish. Only when it returns nil is nobody inside any
// more, and only then may an update stop the app and save its data.
func (s *Service) Close(ctx context.Context, app string, within time.Duration) error {
	if err := s.setDoor(ctx, app, 0); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	return s.gate.Close(ctx, app)
}

func (s *Service) setDoor(ctx context.Context, app string, open int64) error {
	return s.write(ctx, func(q *store.Queries) error {
		return found(q.SetDoor(ctx, store.SetDoorParams{Open: open, ID: app}))
	})
}

func found(n int64, err error) error {
	if err == nil && n == 0 {
		return accounts.ErrNotFound
	}
	return err
}

// Remove closes the door and the port, and forgets who could open the app. Its
// port stays reserved: in browsers, another app there would find what this one
// stored, and its scripts could go on running.
func (s *Service) Remove(ctx context.Context, app string, within time.Duration) error {
	err := s.write(ctx, func(q *store.Queries) error {
		if err := found(q.ForgetTarget(ctx, app)); err != nil {
			return err
		}
		return q.TakeAppFromAll(ctx, app)
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	err = s.gate.Remove(ctx, app)
	s.mu.Lock()
	p := s.ports[app]
	delete(s.ports, app)
	delete(s.appPorts, app)
	s.mu.Unlock()
	if p != nil {
		p.stop()
		<-p.ended
	}
	return err
}

// List returns the apps that somebody may open, by ID.
func (s *Service) List(ctx context.Context, who accounts.Account) ([]App, error) {
	var rows []store.App
	var err error
	if who.Role == accounts.Admin {
		rows, err = s.read.ListApps(ctx)
	} else {
		rows, err = s.read.ListAppsOf(ctx, who.ID)
	}
	apps := make([]App, len(rows))
	for i, row := range rows {
		apps[i] = s.toApp(row)
	}
	return apps, err
}

func (s *Service) toApp(row store.App) App {
	app := App{ID: row.ID, Port: uint16(row.Port), State: Closed, Open: row.Open == 1} //nolint:gosec // only Add writes it
	s.mu.Lock()
	defer s.mu.Unlock()
	switch p := s.ports[row.ID]; {
	case p == nil || !p.ours.Load():
		app.State = NoPort
	case row.Open == 1:
		app.State = Open
	}
	return app
}

// People returns the IDs of the members who were given an app.
func (s *Service) People(ctx context.Context, app string) ([]string, error) {
	row, err := s.read.GetApp(ctx, app)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && row.Target == "") {
		return nil, accounts.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.read.ListPeople(ctx, app)
}

// Give lets a member open an app.
func (s *Service) Give(ctx context.Context, app, account string) error {
	return s.write(ctx, func(q *store.Queries) error {
		return found(q.GiveApp(ctx, store.GiveAppParams{AppID: app, AccountID: account}))
	})
}

// Take ends that, also for connections that are open.
func (s *Service) Take(ctx context.Context, app, account string) error {
	err := s.write(ctx, func(q *store.Queries) error {
		return q.TakeApp(ctx, store.TakeAppParams{AppID: app, AccountID: account})
	})
	if err == nil {
		s.gate.Recheck(app)
	}
	return err
}

// authenticate is asked for every request to an app and returns the
// authenticated account ID for cookie sealing and account-switch checks.
func (s *Service) authenticate(r *http.Request, app string) (string, error) {
	check := func(token string) (accounts.Session, error) { return s.people.Authenticate(r.Context(), token) }
	if identify, ok := r.Context().Value(identifyKey{}).(Identify); ok {
		peer, err := identify(r)
		if err != nil {
			return "", err
		}
		check = func(token string) (accounts.Session, error) {
			return s.people.AuthenticatePeer(r.Context(), token, peer)
		}
	}
	tokens, err := tokensOf(r)
	if err != nil {
		return "", ErrSignedOut
	}
	_, session, err := accounts.OnlySession(tokens, check)
	switch {
	case errors.Is(err, accounts.ErrSignedOut):
		return "", ErrSignedOut
	case err != nil:
		return "", err
	case session.Account.MustChangePassword:
		return "", ErrSignedOut // the sign-in page asks for the new password
	case session.Account.Role == accounts.Admin:
		return session.Account.ID, nil
	}
	ok, err := s.read.MayOpen(r.Context(), store.MayOpenParams{AppID: app, AccountID: session.Account.ID})
	if err == nil && !ok {
		return "", ErrNotAllowed
	}
	if err != nil {
		return "", err
	}
	return session.Account.ID, nil
}

// Identify says who is behind a request from a remote access provider: it checks
// the provider's gateway token and asks IdentifyPeer about the reference. It
// returns ErrNotAllowed for a wrong token, and an empty Peer for somebody whom
// the provider doesn't know. A long connection is asked about every minute.
type Identify func(*http.Request) (accounts.Peer, error)

type (
	identifyKey struct{}
	providerKey struct{}
)

// Through is the way to an app through one remote access provider. It belongs on
// a Unix socket that only this provider can reach, the target of its Publish.
// The ports for apps never believe what a provider writes.
func (s *Service) Through(app string, identify Identify) http.Handler {
	return s.ThroughProvider(app, "", identify)
}

// ThroughProvider is like Through and tags the request with provider so the
// Host allowlist accepts URLs published by that provider only.
func (s *Service) ThroughProvider(app, provider string, identify Identify) http.Handler {
	next := s.gate.Handler(app)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), identifyKey{}, identify)
		if provider != "" {
			ctx = context.WithValue(ctx, providerKey{}, provider)
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Service) allowedHosts(r *http.Request, app string) ([]string, uint16) {
	s.mu.Lock()
	appPort := s.appPorts[app]
	extra := slices.Clone(s.extraHosts)
	prov, hasProv := r.Context().Value(providerKey{}).(string)
	var provHosts []string
	if hasProv && prov != "" {
		provHosts = slices.Clone(s.providerHosts[app+"\x00"+prov])
	}
	s.mu.Unlock()

	if hasProv && prov != "" {
		// Provider traffic is restricted to that provider's published URLs.
		return provHosts, 0
	}
	if r.Context().Value(identifyKey{}) != nil {
		// Legacy Through() without a provider name does not know published names.
		return nil, 0
	}
	return localAllowedHosts(extra), appPort
}

// tokensOf finds the sessions of acasa. Unlike in acasa's own API, Authorization
// often belongs to the app, and then the cookie counts.
func tokensOf(r *http.Request) ([]string, error) {
	for _, header := range r.Header.Values("Authorization") {
		if isSession(header) {
			_, token, _ := strings.Cut(header, " ")
			return []string{strings.TrimSpace(token)}, nil
		}
	}
	return accounts.CookieTokens(r)
}

// signIn is acasa on the address that the visitor already uses. It names the app
// and no address to go back to, so no link can lead somewhere else.
func (s *Service) signIn(r *http.Request, app string) string {
	if r.Context().Value(identifyKey{}) != nil {
		return "" // acasa has another name there, which only the provider knows
	}
	host := (&url.URL{Host: r.Host}).Hostname()
	if host == "" {
		return ""
	}
	to := url.URL{Scheme: "http", Host: host, Path: "/", RawQuery: url.Values{"app": {app}}.Encode()}
	usual := uint16(80)
	if r.TLS != nil {
		to.Scheme, usual = "https", 443
	}
	if s.acasa.Port() != usual {
		to.Host = net.JoinHostPort(host, strconv.Itoa(int(s.acasa.Port())))
	} else if strings.Contains(host, ":") {
		to.Host = "[" + host + "]"
	}
	return to.String()
}
