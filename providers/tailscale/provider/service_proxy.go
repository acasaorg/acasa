package provider

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"time"

	"github.com/acasaorg/acasa/providers/tailscale/proxyproto"
	"github.com/acasaorg/acasa/sdk/remoteaccess"
)

const proxyHeaderTimeout = 2 * time.Second

type serviceConnContextKey struct{}

// serviceConn wraps a loopback connection accepted from a Tailscale Service
// listener after LocalPeerAuth (Danger 4) and exactly one PROXY protocol header
// (Danger 5) have been verified and stripped.
type serviceConn struct {
	net.Conn
	br            *bufio.Reader
	proxySender   netip.AddrPort
	localConnAddr netip.AddrPort
}

func (c *serviceConn) Read(p []byte) (int, error) {
	return c.br.Read(p)
}

type proxyProtoListener struct {
	net.Listener
}

func (l *proxyProtoListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		localConnAddr, err := netip.ParseAddrPort(conn.RemoteAddr().String())
		if err != nil {
			_ = conn.Close()
			continue
		}
		if err := conn.SetReadDeadline(time.Now().Add(proxyHeaderTimeout)); err != nil {
			_ = conn.Close()
			continue
		}
		br := bufio.NewReader(conn)
		// Danger 5: read and validate exactly ONE PROXY protocol header.
		hdr, err := proxyproto.ReadHeader(br)
		if err != nil {
			_ = conn.Close()
			continue
		}
		if err := conn.SetReadDeadline(time.Time{}); err != nil {
			_ = conn.Close()
			continue
		}
		return &serviceConn{
			Conn:          conn,
			br:            br,
			proxySender:   hdr.Source,
			localConnAddr: localConnAddr,
		}, nil
	}
}

// wrapServiceListener enforces Danger 4 (loopback + /proc PID + TCP_ESTABLISHED)
// followed by Danger 5 (exactly one valid PROXY protocol v1/v2 header).
func wrapServiceListener(ln net.Listener) net.Listener {
	return &proxyProtoListener{Listener: remoteaccess.AllowOnlySameProcess(ln)}
}

func (p *Provider) startServiceHTTPProxy(ln net.Listener, pubID, target string) *pubRunner {
	done := make(chan struct{})
	runner := &pubRunner{done: done}
	wrapped := &trackingListener{Listener: wrapServiceListener(ln), runner: runner}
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
		sc, ok := r.Context().Value(serviceConnContextKey{}).(*serviceConn)
		if !ok || sc == nil {
			http.Error(w, "service peer missing", http.StatusForbidden)
			return
		}
		if _, err := p.RegisterServicePeer(r.Context(), pubID, sc.proxySender, sc.localConnAddr, r.Header); err != nil {
			http.Error(w, "service peer verification failed", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	})
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			for cur := c; cur != nil; {
				if sc, ok := cur.(*serviceConn); ok {
					return context.WithValue(ctx, serviceConnContextKey{}, sc)
				}
				u, ok := cur.(interface{ Unwrap() net.Conn })
				if !ok {
					break
				}
				cur = u.Unwrap()
			}
			return ctx
		},
	}
	runner.server = srv
	go func() {
		defer close(done)
		_ = srv.Serve(wrapped)
		transport.CloseIdleConnections()
	}()
	return runner
}

func (p *Provider) startServiceTCPProxy(ln net.Listener, target string) *pubRunner {
	return p.startTCPProxy(wrapServiceListener(ln), target)
}
