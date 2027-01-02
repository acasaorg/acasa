package remoteaccess

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/acasaorg/acasa/internal/accounts"
	"github.com/acasaorg/acasa/internal/service"
	sdk "github.com/acasaorg/acasa/sdk/remoteaccess"
)

// Way is one thing that people can reach through a provider.
type Way struct {
	ID   string // of the publication, such as Home
	Name string
	Port uint32 // outside. 0 is the usual one
	// Serve answers a request of somebody whom the provider knows.
	Serve func(http.ResponseWriter, *http.Request, Visitor)
}

// Visitor is who sends a request, and how they came.
type Visitor struct {
	Peer accounts.Peer
	// Ask finds out again who it is, for example during a long connection. It fails
	// for somebody who isn't in the network any more.
	Ask func(context.Context) (accounts.Peer, error)
	// Home is the address of acasa on the way that the visitor uses, without a path.
	Home string
}

// ErrGone is for a visitor whom the provider doesn't know any more.
var ErrGone = errors.New("remoteaccess: the provider doesn't know this device any more")

// front is where the program of a provider brings the visitors of one Way. Every
// program on the server can open the socket, as it can open the port of acasa. Only
// the one with the token of this connection gets an answer.
type front struct {
	path string
	// close lets nobody in any more, and open requests go on for a moment. One of them
	// can be the click of an admin that waits for this.
	close func()
	ended <-chan struct{}
}

func openFront(ctx context.Context, folder string, m *Manager, way Way) (*front, error) {
	path := filepath.Join(folder, way.ID+".sock")
	// From before acasad started again. Nobody else can write in the folder.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	if l, ok := ln.(*net.UnixListener); ok {
		l.SetUnlinkOnClose(false) // close does it, because the next one has the same path
	}
	if err := os.Chmod(path, 0o666); err != nil { //nolint:gosec // see front
		return nil, errors.Join(err, ln.Close())
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx)) //nolint:gosec // close ends it
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		if err := service.ServeHTTP(ctx, service.EndStuck(ln), answer(m, way)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("nobody gets in from outside any more", "what", way.ID, "error", err)
		}
	}()
	closes := func() {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			slog.Error("a way in from outside stays", "what", way.ID, "error", err)
		}
		cancel()
	}
	return &front{path: path, close: sync.OnceFunc(closes), ended: ended}, nil
}

// answer lets in only whom the provider knows, and only by the name that it has
// published. Then it is a request as from home.
func answer(m *Manager, way Way) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proof := http.Header{}
		for _, name := range []string{sdk.HeaderGatewayToken, sdk.HeaderPeerRef} {
			proof[http.CanonicalHeaderKey(name)] = r.Header.Values(name)
		}
		who := func(ctx context.Context) (accounts.Peer, string, error) {
			caller, err := m.VerifyRequest(ctx, way.ID, proof.Clone())
			if err != nil {
				return accounts.Peer{}, "", err
			}
			peer, ok := caller.AccountPeer()
			if !ok {
				return accounts.Peer{}, "", ErrGone
			}
			return peer, caller.Device, nil
		}
		ask := func(ctx context.Context) (accounts.Peer, error) {
			peer, _, err := who(ctx)
			return peer, err
		}
		sdk.StripForwardHeaders(r.Header)
		peer, device, err := who(r.Context())
		if err != nil {
			// Such as a device with a tag, or one shared from another network.
			http.Error(w, "this device may not open acasa", http.StatusForbidden)
			return
		}
		now := m.Status()
		here, home := addressOf(now, way.ID), addressOf(now, Home)
		if here == nil || home == nil {
			w.Header().Set("Retry-After", "5")
			http.Error(w, "acasa is still connecting", http.StatusServiceUnavailable)
			return
		}
		if !strings.EqualFold(r.Host, here.Host) {
			http.Error(w, "acasa has another name here", http.StatusMisdirectedRequest)
			return
		}
		// The program has opened the connection, so it isn't who visits. Wrong passwords
		// count for each device, and nobody locks out another.
		r.RemoteAddr = peer.Provider + "/" + peer.Subject + "/" + device
		r.TLS = nil
		if here.Scheme == "https" { // the program has the certificate
			r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13, HandshakeComplete: true, ServerName: here.Hostname()}
		}
		way.Serve(w, r, Visitor{Peer: peer, Ask: ask, Home: home.Scheme + "://" + home.Host})
	})
}

// watchEvery is how often a long connection to acasa itself is asked about.
const watchEvery = time.Minute

// WhileKnown ends a request when its visitor isn't in the network any more. The
// gateway does that by itself for apps.
func WhileKnown(next http.Handler) func(http.ResponseWriter, *http.Request, Visitor) {
	return func(w http.ResponseWriter, r *http.Request, v Visitor) {
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		go func() {
			tick := time.NewTicker(watchEvery)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
				}
				if _, err := v.Ask(ctx); err != nil {
					cancel()
					return
				}
			}
		}()
		next.ServeHTTP(w, r.WithContext(ctx))
	}
}
