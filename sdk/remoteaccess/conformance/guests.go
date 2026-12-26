// SPDX-License-Identifier: Apache-2.0

package conformance

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Guests is what only a provider's own tests can do: come in from its network,
// and change something there. All of it belongs to the provider that newProvider
// made last. The tests connect the provider before they call any of it.
type Guests struct {
	// Visit sends one GET request to a published HTTP app, always as the same
	// person, with these headers from the visitor. It takes the same way as a real
	// one: a proxy of the network in front of the provider keeps, adds and removes
	// here what it really does. It returns an error if the app can't be reached.
	Visit func(t *testing.T, client *remoteaccess.Client, publicationID string, headers http.Header) error

	// Dial opens a connection of the same person to a published app, HTTP or TCP.
	Dial func(t *testing.T, client *remoteaccess.Client, publicationID string) (net.Conn, error)

	// Revoke takes away what the person may reach, in the place where that is
	// managed. If the network doesn't tell the provider about it, neither does this.
	Revoke func(t *testing.T, client *remoteaccess.Client)

	// OtherAddress is an address in the network that still has access after
	// Revoke. The visitor writes it into headers.
	OtherAddress string

	// Break makes everything fail that the provider does outside its own process,
	// such as calls to the server of the network, until repair is called.
	Break func(t *testing.T) (repair func())

	// NothingOutside says why there is nothing to break. Only then may Break be nil.
	NothingOutside string
}

func (g *Guests) check(t *testing.T) {
	t.Helper()
	switch {
	case g == nil:
		t.Skip("NOT TESTED: this provider brings no guests yet")
	case g.Visit == nil, g.Dial == nil, g.Revoke == nil, g.OtherAddress == "":
		t.Fatal("Visit, Dial, Revoke and OtherAddress are all needed")
	case g.Break == nil && g.NothingOutside == "":
		t.Fatal("Break is needed, or the reason in NothingOutside")
	}
}

// home is a provider that is connected, with a gateway behind it.
type home struct {
	*Guests
	provider  remoteaccess.Provider
	client    *remoteaccess.Client
	audiences []v1alpha1.Audience
	protocols []v1alpha1.Protocol
	id        string

	web, raw string // sockets of the gateway for HTTP and TCP
	refs     chan string
	ended    chan struct{} // one for each open connection that ended
}

func newHome(t *testing.T, provider remoteaccess.Provider, guests *Guests) *home {
	t.Helper()
	dir := t.TempDir()
	h := &home{
		Guests: guests, provider: provider, client: start(t, provider), id: rand.Text(),
		web: filepath.Join(dir, "web.sock"), raw: filepath.Join(dir, "raw.sock"),
		refs: make(chan string, 64), ended: make(chan struct{}, 64),
	}
	caps := capabilities(t, h.client)
	h.audiences, h.protocols = caps.GetAudiences(), caps.GetProtocols()
	h.listen(t)
	connect(t, h.client)
	return h
}

// listen starts the gateway. It answers an upgrade to a WebSocket and a TCP
// connection by sending everything back.
func (h *home) listen(t *testing.T) {
	t.Helper()
	var token remoteaccess.GatewayToken
	secret := rand.Text()
	if err := token.Set(secret); err != nil {
		t.Fatal(err)
	}
	if _, err := h.client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: secret}); err != nil {
		t.Fatal(err)
	}
	echo := func(from io.Reader, conn net.Conn) {
		_, _ = io.Copy(conn, from)
		_ = conn.Close()
		h.ended <- struct{}{}
	}
	web, err := remoteaccess.ListenUnix(t.Context(), h.web, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	gateway := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, ok := token.VerifyForwardHeaders(r.Header)
		if !ok {
			http.Error(w, "not from the provider", http.StatusForbidden)
			return
		}
		for name := range r.Header {
			if remoteaccess.IsVisitorAddressHeader(name) {
				t.Errorf("the header %s of the visitor reached the gateway", name)
			}
		}
		if r.Header.Get("Upgrade") == "" {
			h.refs <- ref
			return
		}
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
		echo(buf, conn)
	})}
	go func() { _ = gateway.Serve(web) }()
	t.Cleanup(func() { _ = gateway.Close() })

	raw, err := remoteaccess.ListenUnix(t.Context(), h.raw, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	go func() {
		for {
			conn, err := raw.Accept()
			if err != nil {
				return
			}
			go echo(conn, conn)
		}
	}()
}

func (h *home) request(audience v1alpha1.Audience, protocol v1alpha1.Protocol) *v1alpha1.PublishRequest {
	target := h.web
	if protocol == v1alpha1.Protocol_PROTOCOL_TCP {
		target = h.raw
	}
	return &v1alpha1.PublishRequest{Id: h.id, Name: "photos", Protocol: protocol, Target: target, Audience: audience}
}

func (h *home) publish(t *testing.T, audience v1alpha1.Audience, protocol v1alpha1.Protocol) {
	t.Helper()
	if _, err := h.client.Publish(t.Context(), h.request(audience, protocol)); err != nil {
		t.Fatal(err)
	}
	waitForApp(t, h.client, h.id)
}

func (h *home) unpublish(t *testing.T) error {
	t.Helper()
	_, err := h.client.Unpublish(t.Context(), &v1alpha1.UnpublishRequest{Id: h.id})
	return err
}

// visit returns the provider's reference to the person who visits the app now.
func (h *home) visit(t *testing.T, headers http.Header) (ref string, err error) {
	t.Helper()
	if headers == nil {
		headers = http.Header{}
	}
	if err := h.Visit(t, h.client, h.id, headers); err != nil {
		return "", err
	}
	select {
	case ref := <-h.refs:
		return ref, nil
	case <-time.After(time.Second):
		return "", errors.New("no request with the token of the gateway arrived")
	}
}

// mustVisit is visit for somebody who may come in.
func (h *home) mustVisit(t *testing.T) string {
	t.Helper()
	ref, err := h.visit(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ref == "" {
		t.Fatal("the provider gave no reference to its visitor")
	}
	return ref
}

// identify asks the provider itself, because the SDK would hide its mistakes. An
// error is no identity.
func (h *home) identify(t *testing.T, ref string) *v1alpha1.IdentifyPeerResponse {
	t.Helper()
	res, err := h.provider.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: h.id, PeerRef: ref})
	if err != nil {
		return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
	}
	return res
}

func signsIn(res *v1alpha1.IdentifyPeerResponse) bool {
	return res.GetKind() == v1alpha1.IdentityKind_IDENTITY_KIND_USER || res.GetKind() == v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE
}

// private publishes an HTTP app in the private network, the only kind that
// anybody signs in to.
func (h *home) private(t *testing.T) {
	t.Helper()
	if !containsAudience(h.audiences, v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK) || !containsProtocol(h.protocols, v1alpha1.Protocol_PROTOCOL_HTTP) {
		t.Skip("nobody signs in through this provider")
	}
	h.publish(t, v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, v1alpha1.Protocol_PROTOCOL_HTTP)
}

func testPermanentID(t *testing.T, h *home) {
	t.Helper()
	h.private(t)
	res := h.identify(t, h.mustVisit(t))
	if !signsIn(res) {
		return // says that it doesn't know a permanent ID
	}
	subject := strings.TrimSpace(res.GetSubject())
	switch {
	case subject == "" || subject == "0" || strings.TrimSpace(res.GetRealm()) == "":
		t.Errorf("an empty ID or realm is no identity: %v", res)
	case strings.Contains(subject, "@"), strings.EqualFold(subject, strings.TrimSpace(res.GetEmail())),
		strings.EqualFold(subject, strings.TrimSpace(res.GetDisplayName())):
		t.Errorf("an address or a name isn't permanent, so the kind has to be NAME_ONLY: %v", res)
	}
}

func testChangedAudience(t *testing.T, h *home) {
	t.Helper()
	private, internet := v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK, v1alpha1.Audience_AUDIENCE_INTERNET
	if !containsAudience(h.audiences, internet) {
		t.Skip("this provider has only one audience")
	}
	h.private(t)
	for _, next := range []v1alpha1.Audience{internet, private} {
		old := h.mustVisit(t)
		h.publish(t, next, v1alpha1.Protocol_PROTOCOL_HTTP)
		if res := h.identify(t, old); res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
			t.Errorf("after the change to %v, a reference from before is still %v", next, res)
		}
	}
}

// addressHeaders names the other address in each header, one at a time.
func (h *home) addressHeaders() []http.Header {
	names := remoteaccess.VisitorAddressHeaders()
	all := make([]http.Header, 0, len(names))
	for _, name := range names {
		value := h.OtherAddress
		if name == "Forwarded" {
			if strings.Contains(value, ":") {
				value = `"[` + value + `]"`
			}
			value = "for=" + value
		}
		all = append(all, http.Header{name: {value}})
	}
	return all
}

func testVisitorHeaders(t *testing.T, h *home) {
	t.Helper()
	h.private(t)
	plain := h.identify(t, h.mustVisit(t))
	for _, headers := range h.addressHeaders() {
		ref, err := h.visit(t, headers)
		if err != nil {
			continue // refusing is fine
		}
		if res := h.identify(t, ref); signsIn(res) &&
			(!signsIn(plain) || res.GetSubject() != plain.GetSubject() || res.GetRealm() != plain.GetRealm()) {
			t.Errorf("a visitor who sends %v turns from %v into %v", headers, plain, res)
		}
	}
}

func testRevoked(t *testing.T, h *home) {
	t.Helper()
	h.private(t)
	old := h.mustVisit(t)
	if !signsIn(h.identify(t, old)) {
		t.Fatal("the guest isn't signed in, so there is nothing to take away")
	}
	h.Revoke(t, h.client)
	if res := h.identify(t, old); signsIn(res) {
		t.Errorf("without access, a reference from before is still %v", res)
	}
	for _, headers := range append([]http.Header{{}}, h.addressHeaders()...) {
		ref, err := h.visit(t, headers)
		if err != nil {
			if len(headers) == 0 {
				return // the network lets nobody through, whatever they send
			}
			continue
		}
		if res := h.identify(t, ref); signsIn(res) {
			t.Errorf("without access, a new visit with %v is %v", headers, res)
		}
	}
}

func testOpenConnections(t *testing.T, newHome func(*testing.T) *home) {
	t.Helper()
	overHTTP, overTCP := v1alpha1.Protocol_PROTOCOL_HTTP, v1alpha1.Protocol_PROTOCOL_TCP
	ends := map[string]func(*testing.T, *home, v1alpha1.Protocol) error{
		"Unpublish": func(t *testing.T, h *home, _ v1alpha1.Protocol) error {
			t.Helper()
			return h.unpublish(t)
		},
		"Disconnect": func(t *testing.T, h *home, _ v1alpha1.Protocol) error {
			t.Helper()
			_, err := h.client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{})
			return err
		},
		"another protocol": func(t *testing.T, h *home, now v1alpha1.Protocol) error {
			t.Helper()
			next := overHTTP
			if now == overHTTP {
				next = overTCP
			}
			if !containsProtocol(h.protocols, next) {
				t.Skip("this provider has only one protocol")
			}
			_, err := h.client.Publish(t.Context(), h.request(h.audiences[0], next))
			return err
		},
	}
	for _, protocol := range []v1alpha1.Protocol{overHTTP, overTCP} {
		for name, end := range ends {
			t.Run(fmt.Sprintf("%v and %s", protocol, name), func(t *testing.T) {
				h := newHome(t)
				if !containsProtocol(h.protocols, protocol) {
					t.Skip("not a protocol of this provider")
				}
				h.publish(t, h.audiences[0], protocol)
				conn, err := h.Dial(t, h.client, h.id)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				from := bufio.NewReader(conn)
				if protocol == overHTTP {
					openWebSocket(t, conn, from)
				}
				if answer, err := ask(conn, from, "before\n", 5*time.Second); answer != "before\n" {
					t.Fatalf("the open connection doesn't work: %q, %v", answer, err)
				}
				if err := end(t, h, protocol); err != nil {
					t.Fatal(err)
				}
				if answer, _ := ask(conn, from, "after\n", 300*time.Millisecond); answer != "" {
					t.Errorf("the connection from before still works, and got %q", answer)
				}
				select {
				case <-h.ended:
				case <-time.After(3 * time.Second):
					t.Error("the connection to the gateway is still open")
				}
			})
		}
	}
}

func openWebSocket(t *testing.T, conn net.Conn, from *bufio.Reader) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, "GET / HTTP/1.1\r\nHost: photos\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	res, err := http.ReadResponse(from, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close() // empty: after a 101, the connection goes on without HTTP
	if res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("a WebSocket got %s", res.Status)
	}
}

func ask(conn net.Conn, from *bufio.Reader, line string, limit time.Duration) (string, error) {
	_ = conn.SetDeadline(time.Now().Add(limit))
	if _, err := io.WriteString(conn, line); err != nil {
		return "", err
	}
	return from.ReadString('\n')
}

// testNotReady checks that no app looks reachable while the provider is off.
func testNotReady(t *testing.T, provider remoteaccess.Provider) {
	t.Helper()
	client := start(t, provider)
	audience, protocol := supportedPair(t, capabilities(t, client))
	req := &v1alpha1.PublishRequest{Id: rand.Text(), Name: "photos", Protocol: protocol, Target: "/tmp/gateway.sock", Audience: audience}
	if _, err := client.Publish(t.Context(), req); err != nil {
		assertCode(t, err, codes.FailedPrecondition)
	}
	checkNotReady(t, "before Connect", current(t, client))
	connect(t, client)
	if _, err := client.Publish(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	waitForApp(t, client, req.GetId())
	if _, err := client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err != nil {
		t.Fatal(err)
	}
	checkNotReady(t, "after Disconnect", current(t, client))
}

func checkNotReady(t *testing.T, when string, now *v1alpha1.WatchStatusResponse) {
	t.Helper()
	if now.GetState() == v1alpha1.State_STATE_READY {
		return
	}
	for _, app := range now.GetPublications() {
		if app.GetState() == v1alpha1.State_STATE_READY || len(app.GetUrls()) > 0 {
			t.Errorf("%s, the provider is %v, but an app is %v at %q", when, now.GetState(), app.GetState(), app.GetUrls())
		}
	}
}

// testFailures checks that nothing counts as stopped before it is.
func testFailures(t *testing.T, newHome func(*testing.T) *home) {
	t.Helper()
	published := func(t *testing.T) *home {
		t.Helper()
		h := newHome(t)
		if h.Break == nil {
			t.Skip("nothing can fail: " + h.NothingOutside)
		}
		h.publish(t, h.audiences[0], h.protocols[0])
		return h
	}
	stillThere := func(t *testing.T, h *home) {
		t.Helper()
		if app := findPublication(current(t, h.client), h.id); app.GetState() != v1alpha1.State_STATE_FAILED {
			t.Errorf("an app that couldn't be stopped has to stay in the status as failed, but it is %v", app)
		}
	}
	t.Run("Unpublish", func(t *testing.T) {
		h := published(t)
		repair := h.Break(t)
		if h.unpublish(t) == nil {
			t.Error("Unpublish failed, but reported success")
		}
		stillThere(t, h)
		repair()
		if err := h.unpublish(t); err != nil {
			t.Fatalf("a second try: %v", err)
		}
		if app := findPublication(current(t, h.client), h.id); app != nil {
			t.Errorf("after the second try, there is still %v", app)
		}
	})
	t.Run("Disconnect", func(t *testing.T) {
		h := published(t)
		repair := h.Break(t)
		if _, err := h.client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err == nil {
			t.Error("Disconnect failed, but reported success")
		}
		if now := current(t, h.client); now.GetState() != v1alpha1.State_STATE_FAILED {
			t.Errorf("a provider that couldn't disconnect has to be failed, but it is %v", now.GetState())
		}
		stillThere(t, h)
		repair()
		if _, err := h.client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err != nil {
			t.Fatalf("a second try: %v", err)
		}
		waitFor(t, h.client, "the provider to be off", func(now *v1alpha1.WatchStatusResponse) bool {
			return now.GetState() == v1alpha1.State_STATE_OFF
		})
	})
	t.Run("Connect again", func(t *testing.T) {
		h := published(t)
		repair := h.Break(t)
		defer repair()
		_, _ = h.client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`})
		waitFor(t, h.client, "an end of the attempt", func(now *v1alpha1.WatchStatusResponse) bool {
			return now.GetState() != v1alpha1.State_STATE_WORKING
		})
		checkNotReady(t, "after a failed Connect", current(t, h.client))
	})
}

// connect waits until the provider is ready, because Connect returns before.
func connect(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, client, "the provider to be ready", func(now *v1alpha1.WatchStatusResponse) bool {
		return now.GetState() == v1alpha1.State_STATE_READY
	})
}

func waitForApp(t *testing.T, client *remoteaccess.Client, id string) {
	t.Helper()
	waitFor(t, client, "the published app to be ready", func(now *v1alpha1.WatchStatusResponse) bool {
		return findPublication(now, id).GetState() == v1alpha1.State_STATE_READY
	})
}

// current returns the status now.
func current(t *testing.T, client *remoteaccess.Client) *v1alpha1.WatchStatusResponse {
	t.Helper()
	return waitFor(t, client, "a status", func(*v1alpha1.WatchStatusResponse) bool { return true })
}

func waitFor(t *testing.T, client *remoteaccess.Client, what string, is func(*v1alpha1.WatchStatusResponse) bool) *v1alpha1.WatchStatusResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for {
		now, err := stream.Recv()
		if status.Code(err) == codes.DeadlineExceeded {
			t.Fatalf("waited in vain for %s", what)
		}
		if err != nil {
			t.Fatal(err)
		}
		if is(now) {
			return now
		}
	}
}
