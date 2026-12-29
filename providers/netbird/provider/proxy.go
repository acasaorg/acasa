package provider

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"sync"
	"time"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

const proxyReadHeaderDelay = 10 * time.Second

// pubRunner owns one NetBird peer's overlay listener and all active
// HTTP/WebSocket or TCP connections. Calling block() closes every active
// connection and rejects new visitors immediately while keeping the listener
// bound; calling stop() blocks, closes the listener, and waits for goroutines.
type pubRunner struct {
	ln       net.Listener
	done     chan struct{}
	wg       sync.WaitGroup
	stopOnce sync.Once

	mu      sync.Mutex
	blocked bool
	conns   map[net.Conn]struct{}
	server  *http.Server
	chanLn  *chanListener
}

type trackedConn struct {
	net.Conn
	runner    *pubRunner
	closeOnce sync.Once
	closeErr  error
}

func (c *trackedConn) Unwrap() net.Conn {
	return c.Conn
}

func (c *trackedConn) Close() error {
	c.closeOnce.Do(func() {
		c.runner.untrackConn(c)
		c.closeErr = c.Conn.Close()
	})
	return c.closeErr
}

type chanListener struct {
	addr   net.Addr
	ch     chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{
		addr:   addr,
		ch:     make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *chanListener) enqueue(c net.Conn) {
	select {
	case <-l.closed:
		_ = c.Close()
		return
	default:
	}
	select {
	case l.ch <- c:
	case <-l.closed:
		_ = c.Close()
	}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case <-l.closed:
		return nil, net.ErrClosed
	case c := <-l.ch:
		return c, nil
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() {
		close(l.closed)
		for {
			select {
			case c := <-l.ch:
				_ = c.Close()
			default:
				return
			}
		}
	})
	return nil
}

func (l *chanListener) Addr() net.Addr {
	return l.addr
}

func (r *pubRunner) wrapConn(c net.Conn) net.Conn {
	tc := &trackedConn{Conn: c, runner: r}
	r.mu.Lock()
	if r.blocked {
		r.mu.Unlock()
		_ = c.Close()
		return nil
	}
	if r.conns == nil {
		r.conns = make(map[net.Conn]struct{})
	}
	r.conns[tc] = struct{}{}
	r.mu.Unlock()
	return tc
}

func (r *pubRunner) untrackConn(c net.Conn) {
	r.mu.Lock()
	delete(r.conns, c)
	r.mu.Unlock()
}

func (r *pubRunner) block() {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.blocked {
		r.mu.Unlock()
		return
	}
	r.blocked = true
	conns := make([]net.Conn, 0, len(r.conns))
	for c := range r.conns {
		conns = append(conns, c)
	}
	clear(r.conns)
	srv := r.server
	cln := r.chanLn
	r.mu.Unlock()

	if cln != nil {
		_ = cln.Close()
	}
	for _, c := range conns {
		_ = c.Close()
	}
	if srv != nil {
		_ = srv.Close()
	}
}

func (r *pubRunner) stop() {
	if r == nil {
		return
	}
	r.block()
	r.stopOnce.Do(func() {
		if r.ln != nil {
			_ = r.ln.Close()
		}
		if r.done != nil {
			<-r.done
		}
		r.wg.Wait()
	})
}

func (p *Provider) startRunner(pubID string, proto v1alpha1.Protocol, target string, ln net.Listener) *pubRunner {
	r := &pubRunner{
		ln:   ln,
		done: make(chan struct{}),
	}
	switch proto {
	case v1alpha1.Protocol_PROTOCOL_HTTP:
		cln := newChanListener(ln.Addr())
		r.chanLn = cln
		transport := &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				c, err := d.DialContext(ctx, "unix", target)
				if err != nil {
					return nil, err
				}
				tc := r.wrapConn(c)
				if tc == nil {
					return nil, net.ErrClosed
				}
				return tc, nil
			},
		}
		proxy := &httputil.ReverseProxy{
			Transport: transport,
			Rewrite: func(pr *httputil.ProxyRequest) {
				pr.SetURL(&url.URL{Scheme: "http", Host: "acasa.local"})
				pr.Out.Host = pr.In.Host
			},
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				http.Error(w, "gateway unavailable", http.StatusBadGateway)
			},
		}
		srv := &http.Server{
			ReadHeaderTimeout: proxyReadHeaderDelay,
			Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if target == "" {
					http.Error(w, "gateway unavailable", http.StatusServiceUnavailable)
					return
				}
				// Caller IP comes strictly from the NetBird overlay connection's
				// RemoteAddr, never from any visitor HTTP header.
				var callerIP netip.Addr
				if ap, err := netip.ParseAddrPort(req.RemoteAddr); err == nil {
					callerIP = ap.Addr().Unmap()
				}
				if _, err := p.RegisterForwardedRequest(pubID, callerIP, req.Header); err != nil {
					http.Error(w, "forbidden", http.StatusForbidden)
					return
				}
				proxy.ServeHTTP(w, req)
			}),
		}
		r.server = srv
		r.wg.Add(1)
		go func() {
			defer r.wg.Done()
			_ = srv.Serve(cln)
			transport.CloseIdleConnections()
		}()
		go func() {
			defer close(r.done)
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				tc := r.wrapConn(c)
				if tc == nil {
					continue
				}
				cln.enqueue(tc)
			}
		}()

	case v1alpha1.Protocol_PROTOCOL_TCP:
		go func() {
			defer close(r.done)
			for {
				in, err := ln.Accept()
				if err != nil {
					return
				}
				if target == "" || !p.gatewayToken.Has() {
					_ = in.Close()
					continue
				}
				tc := r.wrapConn(in)
				if tc == nil {
					continue
				}
				r.wg.Add(1)
				go func(src net.Conn) {
					defer r.wg.Done()
					pipeUnix(r, src, target)
				}(tc)
			}
		}()
	}
	return r
}

func pipeUnix(r *pubRunner, src net.Conn, target string) {
	defer func() { _ = src.Close() }()
	var d net.Dialer
	dstRaw, err := d.DialContext(context.Background(), "unix", target)
	if err != nil {
		return
	}
	dst := r.wrapConn(dstRaw)
	if dst == nil {
		return
	}
	defer func() { _ = dst.Close() }()
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(dst, src)
		_ = dst.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(src, dst)
		_ = src.Close()
	}()
	wg.Wait()
}
