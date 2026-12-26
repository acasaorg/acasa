package provider

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"strconv"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/providers/wireguard/tunnel"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const (
	defaultHTTPPort   = uint16(80)
	defaultTCPPort    = uint16(8080)
	maxAppNumber      = 254
	maxPeerRefsPerPub = 4096
)

type pubSpec struct {
	id       string
	name     string
	protocol v1alpha1.Protocol
	port     uint16
	target   string
	audience v1alpha1.Audience
	appNum   uint8
	gen      uint64
}

type publication struct {
	id        string
	name      string
	protocol  v1alpha1.Protocol
	port      uint16
	target    string
	audience  v1alpha1.Audience
	appNum    uint8
	gen       uint64
	state     v1alpha1.State
	urls      []string
	errorCode string
	runner    *pubRunner
}

func (pub *publication) snapshot() pubSpec {
	return pubSpec{
		id:       pub.id,
		name:     pub.name,
		protocol: pub.protocol,
		port:     pub.port,
		target:   pub.target,
		audience: pub.audience,
		appNum:   pub.appNum,
		gen:      pub.gen,
	}
}

type pubRunner struct {
	ln     net.Listener
	server *http.Server
	done   chan struct{}
	once   sync.Once

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
}

func (r *pubRunner) trackConn(c net.Conn) bool {
	r.mu.Lock()
	closed := r.closed
	if !closed {
		if r.conns == nil {
			r.conns = map[net.Conn]struct{}{}
		}
		r.conns[c] = struct{}{}
	}
	r.mu.Unlock()
	if closed { // Close takes the lock too
		_ = c.Close()
	}
	return !closed
}

func (r *pubRunner) untrackConn(c net.Conn) {
	r.mu.Lock()
	delete(r.conns, c)
	r.mu.Unlock()
}

func (r *pubRunner) stop() {
	r.once.Do(func() {
		r.mu.Lock()
		r.closed = true
		conns := make([]net.Conn, 0, len(r.conns))
		for c := range r.conns {
			conns = append(conns, c)
		}
		clear(r.conns)
		r.mu.Unlock()

		for _, c := range conns {
			_ = c.Close()
		}
		if r.server != nil {
			_ = r.server.Close()
		}
		if r.ln != nil {
			_ = r.ln.Close()
		}
		if r.done != nil {
			<-r.done
		}
	})
}

type peerContextKey struct{}

type trackedConn struct {
	net.Conn
	peerRef string
	runner  *pubRunner
}

func (c *trackedConn) Close() error {
	c.runner.untrackConn(c)
	return c.Conn.Close()
}

type trackedListener struct {
	net.Listener
	onAccept func(*tunnel.Conn) (*trackedConn, error)
}

func (l *trackedListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc, ok := conn.(*tunnel.Conn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("wireguard: unexpected tunnel connection type")
	}
	return l.onAccept(tc)
}

// Publish exposes one app on its own address inside the WireGuard tunnel.
// Re-publishing an existing ID updates it in place without duplicating it.
func (p *Provider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	port := defaultHTTPPort
	if req.GetProtocol() == v1alpha1.Protocol_PROTOCOL_TCP {
		port = defaultTCPPort
	}
	if req.GetPort() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "port must be between 0 and 65535")
	}
	if req.GetPort() > 0 {
		port = uint16(req.GetPort()) //nolint:gosec // bounded to 0..65535 above
	}

	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil { // given up while it waited
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	existing, exists := p.pubs[req.GetId()]
	var (
		oldRunner *pubRunner
		restart   bool
	)
	if !exists {
		if p.nextApp == 0 || p.nextApp > maxAppNumber {
			p.mu.Unlock()
			return nil, status.Error(codes.ResourceExhausted, "no tunnel app addresses left")
		}
		appNum := p.nextApp
		p.nextApp++
		existing = &publication{
			id:       req.GetId(),
			name:     req.GetName(),
			protocol: req.GetProtocol(),
			port:     port,
			target:   req.GetTarget(),
			audience: req.GetAudience(),
			appNum:   appNum,
			gen:      1,
			state:    v1alpha1.State_STATE_OFF,
		}
		p.pubs[req.GetId()] = existing
		restart = true
		if p.tun != nil {
			if err := p.applyDevicesLocked(); err != nil {
				delete(p.pubs, req.GetId())
				p.mu.Unlock()
				p.handleFatalDeviceError(err)
				return nil, status.Errorf(codes.Internal, "update devices for publication: %v", err)
			}
		}
	} else {
		restart = existing.protocol != req.GetProtocol() || existing.port != port || existing.target != req.GetTarget()
		existing.name = req.GetName()
		existing.protocol = req.GetProtocol()
		existing.port = port
		existing.target = req.GetTarget()
		existing.audience = req.GetAudience()
		if restart {
			existing.gen++
			if existing.runner != nil {
				oldRunner = existing.runner
				existing.runner = nil
			}
			clear(p.peerRefs[existing.id])
		}
	}
	tun := p.tun
	needStart := tun != nil && (restart || existing.runner == nil)
	spec := existing.snapshot()
	p.notifyLocked()
	p.mu.Unlock()

	if oldRunner != nil {
		oldRunner.stop()
	}
	if needStart {
		if err := p.startPublication(tun, spec); err != nil {
			p.markPublicationFailed(spec, "listen_failed")
			return nil, status.Errorf(codes.Internal, "start publication listener: %v", err)
		}
	}
	return &v1alpha1.PublishResponse{}, nil
}

// Unpublish stops and removes a published app and clears its peer references.
func (p *Provider) Unpublish(ctx context.Context, req *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	p.lifecycleMu.Lock()
	defer p.lifecycleMu.Unlock()
	if err := ctx.Err(); err != nil { // given up while it waited
		return nil, status.FromContextError(err).Err()
	}

	p.mu.Lock()
	pub, ok := p.pubs[req.GetId()]
	if !ok {
		p.mu.Unlock()
		return &v1alpha1.UnpublishResponse{}, nil
	}
	runner := pub.runner
	delete(p.pubs, req.GetId())
	delete(p.peerRefs, req.GetId())
	var devErr error
	if p.tun != nil {
		devErr = p.applyDevicesLocked()
	}
	p.notifyLocked()
	p.mu.Unlock()

	if runner != nil {
		runner.stop()
	}
	if devErr != nil {
		p.handleFatalDeviceError(devErr)
	}
	return &v1alpha1.UnpublishResponse{}, nil
}

func (p *Provider) markPublicationFailed(spec pubSpec, code string) {
	p.mu.Lock()
	if cur, ok := p.pubs[spec.id]; ok && cur.gen == spec.gen {
		cur.state = v1alpha1.State_STATE_FAILED
		cur.errorCode = code
		cur.urls = nil
		p.notifyLocked()
	}
	p.mu.Unlock()
}

func (p *Provider) handleFatalDeviceError(err error) {
	if errors.Is(err, tunnel.ErrBadDevice) || errors.Is(err, tunnel.ErrAddressUsed) {
		return
	}
	p.stopAllAndSetState(v1alpha1.State_STATE_FAILED, "tunnel_failed")
}

func (p *Provider) startPublication(tun *tunnel.Tunnel, spec pubSpec) error {
	ln, err := tun.Listen(spec.appNum, spec.port)
	if err != nil {
		return err
	}
	appIP := tun.AppAddress(spec.appNum).String()
	var (
		runner *pubRunner
		urlStr string
	)
	if spec.protocol == v1alpha1.Protocol_PROTOCOL_HTTP {
		runner = p.startHTTPProxy(ln, spec.id, spec.target)
		if spec.port == defaultHTTPPort {
			urlStr = "http://" + appIP
		} else {
			urlStr = "http://" + net.JoinHostPort(appIP, strconv.Itoa(int(spec.port)))
		}
	} else {
		runner = p.startTCPProxy(ln, spec.target)
		urlStr = "tcp://" + net.JoinHostPort(appIP, strconv.Itoa(int(spec.port)))
	}

	p.mu.Lock()
	// Check if publication was unpublished, updated, or tunnel changed while starting.
	cur, ok := p.pubs[spec.id]
	if !ok || cur.gen != spec.gen || p.tun != tun {
		p.mu.Unlock()
		runner.stop()
		return nil
	}
	prev := cur.runner
	cur.runner = runner
	cur.state = v1alpha1.State_STATE_READY
	cur.errorCode = ""
	cur.urls = []string{urlStr}
	p.notifyLocked()
	p.mu.Unlock()

	if prev != nil {
		prev.stop()
	}
	return nil
}

func (p *Provider) startHTTPProxy(ln net.Listener, pubID, target string) *pubRunner {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", target)
		},
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			peerRef, _ := pr.In.Context().Value(peerContextKey{}).(string)
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "acasa-gateway"
			pr.Out.Host = pr.In.Host
			if err := p.gatewayToken.ForwardHeaders(pr.Out.Header, peerRef); err != nil {
				// Defensive: outer handler already checks Has().
				remoteaccess.StripForwardHeaders(pr.Out.Header)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "gateway unavailable", http.StatusBadGateway)
		},
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !p.gatewayToken.Has() {
			http.Error(w, "gateway token not set", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	})

	// It closes the connections itself, because an http.Server forgets those that
	// became a WebSocket.
	runner := &pubRunner{done: make(chan struct{})}
	wrapped := &trackedListener{
		Listener: ln,
		onAccept: func(tc *tunnel.Conn) (*trackedConn, error) {
			conn := &trackedConn{Conn: tc, peerRef: rand.Text(), runner: runner}
			if !runner.trackConn(conn) {
				return nil, net.ErrClosed
			}
			p.registerPeerRef(pubID, conn.peerRef, tc.Device)
			return conn, nil
		},
	}

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if tc, ok := c.(*trackedConn); ok {
				return context.WithValue(ctx, peerContextKey{}, tc.peerRef)
			}
			return ctx
		},
	}
	runner.ln, runner.server = wrapped, srv
	go func() {
		defer close(runner.done)
		_ = srv.Serve(wrapped)
		transport.CloseIdleConnections()
	}()
	return runner
}

func (p *Provider) startTCPProxy(ln net.Listener, target string) *pubRunner {
	done := make(chan struct{})
	runner := &pubRunner{ln: ln, done: done}
	go func() {
		defer close(done)
		for {
			clientConn, err := ln.Accept()
			if err != nil {
				return
			}
			if !p.gatewayToken.Has() {
				_ = clientConn.Close()
				continue
			}
			if !runner.trackConn(clientConn) {
				continue
			}
			go func(c net.Conn) {
				defer runner.untrackConn(c)
				pipeUnix(c, target)
			}(clientConn)
		}
	}()
	return runner
}

func pipeUnix(client net.Conn, target string) {
	defer func() { _ = client.Close() }()
	var d net.Dialer
	backend, err := d.DialContext(context.Background(), "unix", target)
	if err != nil {
		return
	}
	defer func() { _ = backend.Close() }()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(backend, client)
		_ = backend.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(client, backend)
		_ = client.Close()
	}()
	wg.Wait()
}

func (p *Provider) registerPeerRef(pubID, ref string, device tunnel.PublicKey) {
	p.mu.Lock()
	defer p.mu.Unlock()
	byPub := p.peerRefs[pubID]
	if byPub == nil {
		byPub = map[string]peerRecord{}
		p.peerRefs[pubID] = byPub
	}
	if len(byPub) >= maxPeerRefsPerPub {
		var (
			oldestKey string
			oldestSeq uint64
		)
		for k, rec := range byPub {
			if oldestKey == "" || rec.seq < oldestSeq {
				oldestKey = k
				oldestSeq = rec.seq
			}
		}
		if oldestKey != "" {
			delete(byPub, oldestKey)
		}
	}
	p.peerSeq++
	byPub[ref] = peerRecord{device: device, seq: p.peerSeq}
}

// MakeDevice generates a fresh WireGuard key pair and QR-code config text for
// device number without saving the device's private key.
func (p *Provider) MakeDevice(_ context.Context, req *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error) {
	num := req.GetNumber()
	if num < 1 || num > maxAppNumber {
		return nil, status.Error(codes.InvalidArgument, "device number must be between 1 and 254")
	}

	p.mu.Lock()
	endpoint := p.endpoint
	port := p.port
	if port == 0 {
		port = defaultPort
	}
	network := p.network
	serverPub := p.serverPub
	p.mu.Unlock()

	if endpoint == "" {
		return nil, status.Error(codes.FailedPrecondition, "wireguard endpoint is not configured")
	}

	priv, err := tunnel.NewPrivateKey()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "generate device key: %v", err)
	}
	defer clear(priv[:])

	pub, err := priv.Public()
	if err != nil {
		return nil, status.Errorf(codes.Internal, "derive device public key: %v", err)
	}
	settings, err := tunnel.FormatDeviceSettings(serverPub, network, priv, uint8(num), endpoint, port)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	return &v1alpha1.MakeDeviceResponse{
		Subject:  pub.String(),
		Settings: settings,
	}, nil
}

// SetDevices replaces the complete list of allowed WireGuard devices and cuts
// off removed or downgraded devices before returning.
func (p *Provider) SetDevices(_ context.Context, req *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error) {
	next := make([]deviceRecord, 0, len(req.GetDevices()))
	allowed := make(map[tunnel.PublicKey]map[string]bool, len(req.GetDevices()))
	for _, d := range req.GetDevices() {
		if d.GetNumber() < 1 || d.GetNumber() > maxAppNumber {
			return nil, status.Error(codes.InvalidArgument, "device number must be between 1 and 254")
		}
		key, err := tunnel.ParsePublicKey(d.GetSubject())
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, fmt.Sprintf("invalid device public key: %v", err))
		}
		pubSet := make(map[string]bool, len(d.GetPublicationIds()))
		for _, id := range d.GetPublicationIds() {
			pubSet[id] = true
		}
		next = append(next, deviceRecord{
			key:            key,
			number:         uint8(d.GetNumber()), //nolint:gosec // bounded to 1..254 above
			publicationIDs: pubSet,
		})
		allowed[key] = pubSet
	}

	p.mu.Lock()
	prev := p.devices
	p.devices = next
	if err := p.applyDevicesLocked(); err != nil {
		p.devices = prev
		p.mu.Unlock()
		switch {
		case errors.Is(err, tunnel.ErrBadDevice):
			return nil, status.Error(codes.InvalidArgument, err.Error())
		case errors.Is(err, tunnel.ErrAddressUsed):
			return nil, status.Error(codes.FailedPrecondition, err.Error())
		default:
			p.stopAllAndSetState(v1alpha1.State_STATE_FAILED, "tunnel_failed")
			return nil, status.Errorf(codes.Internal, "apply devices: %v", err)
		}
	}
	// Prune peer references for removed devices or revoked publications.
	for pubID, refs := range p.peerRefs {
		for ref, rec := range refs {
			if !allowed[rec.device][pubID] {
				delete(refs, ref)
			}
		}
	}
	p.mu.Unlock()
	return &v1alpha1.SetDevicesResponse{}, nil
}

// IdentifyPeer returns the WireGuard device identity behind peer_ref if the
// device is still active and authorized for publication_id.
func (p *Provider) IdentifyPeer(_ context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	pub, ok := p.pubs[req.GetPublicationId()]
	if !ok || pub.protocol != v1alpha1.Protocol_PROTOCOL_HTTP {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	rec, ok := p.peerRefs[req.GetPublicationId()][req.GetPeerRef()]
	if !ok {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
	}
	for _, d := range p.devices {
		if d.key == rec.device && d.publicationIDs[req.GetPublicationId()] {
			return &v1alpha1.IdentifyPeerResponse{
				Kind:    v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE,
				Subject: rec.device.String(),
				Realm:   p.realm,
			}, nil
		}
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}, nil
}
