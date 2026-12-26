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

	mu     sync.Mutex
	closed bool
	conns  map[net.Conn]struct{}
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
	})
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
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(ln)
		transport.CloseIdleConnections()
	}()
	return &pubRunner{ln: ln, server: srv, done: done}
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
