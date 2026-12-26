package provider

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sync"
	"time"
)

type pubRunner struct {
	ln     net.Listener
	server *http.Server
	done   chan struct{}
	once   sync.Once
	wg     sync.WaitGroup

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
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

type trackingListener struct {
	net.Listener
	runner *pubRunner
}

func (l *trackingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	tc := l.runner.wrapConn(c)
	if tc == nil {
		return nil, net.ErrClosed
	}
	return tc, nil
}

func (r *pubRunner) wrapConn(c net.Conn) net.Conn {
	tc := &trackedConn{Conn: c, runner: r}
	if !r.trackConn(tc) {
		return nil
	}
	return tc
}

func (r *pubRunner) trackConn(c net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		_ = c.Close()
		return false
	}
	if r.conns == nil {
		r.conns = make(map[net.Conn]struct{})
	}
	r.conns[c] = struct{}{}
	return true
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
		r.wg.Wait()
	})
}

func (p *Provider) startHTTPProxy(ln net.Listener, pubID, target string) *pubRunner {
	done := make(chan struct{})
	runner := &pubRunner{done: done}
	wrapped := &trackingListener{Listener: ln, runner: runner}
	runner.ln = wrapped

	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", target)
			if err != nil {
				return nil, err
			}
			tc := runner.wrapConn(c)
			if tc == nil {
				return nil, net.ErrClosed
			}
			return tc, nil
		},
	}
	proxy := &httputil.ReverseProxy{
		Transport: transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme = "http"
			pr.Out.URL.Host = "acasa-gateway"
			pr.Out.Host = pr.In.Host
			// Headers were already verified, stripped, and stamped before ServeHTTP.
			pr.Out.Header = pr.In.Header.Clone()
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
			http.Error(w, "gateway unavailable", http.StatusBadGateway)
		},
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if target == "" || !p.gatewayToken.Has() {
			http.Error(w, "gateway unavailable", http.StatusServiceUnavailable)
			return
		}
		addrPort, err := netip.ParseAddrPort(r.RemoteAddr)
		if err != nil {
			if _, fwdErr := p.forwardWithoutIdentity(r.Header); fwdErr != nil {
				http.Error(w, "gateway token not set", http.StatusServiceUnavailable)
				return
			}
			proxy.ServeHTTP(w, r)
			return
		}
		if _, err := p.RegisterDirectPeer(r.Context(), pubID, addrPort, r.Header); err != nil {
			http.Error(w, "peer verification failed", http.StatusBadGateway)
			return
		}
		proxy.ServeHTTP(w, r)
	})

	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	runner.server = srv
	go func() {
		defer close(done)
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
			if target == "" || !p.gatewayToken.Has() {
				_ = clientConn.Close()
				continue
			}
			tc := runner.wrapConn(clientConn)
			if tc == nil {
				continue
			}
			runner.wg.Add(1)
			go func(c net.Conn) {
				defer runner.wg.Done()
				pipeUnix(runner, c, target)
			}(tc)
		}
	}()
	return runner
}

func pipeUnix(runner *pubRunner, client net.Conn, target string) {
	defer func() { _ = client.Close() }()
	var d net.Dialer
	backendRaw, err := d.DialContext(context.Background(), "unix", target)
	if err != nil {
		return
	}
	backend := runner.wrapConn(backendRaw)
	if backend == nil {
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
