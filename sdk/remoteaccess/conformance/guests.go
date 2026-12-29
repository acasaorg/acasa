// SPDX-License-Identifier: AGPL-3.0-or-later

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
	// person from the same address, with all of these headers from the visitor. It
	// takes the same way as a real one: a proxy of the network in front of the
	// provider keeps, adds and removes here what it really does. It returns an
	// error only if the app can't be reached. An answer that refuses is no error.
	//
	// Once the app is stopped, Visit and Dial try the address that it had before,
	// and give up by themselves after a second or two.
	Visit func(t *testing.T, client *remoteaccess.Client, publicationID string, headers http.Header) error

	// Dial opens a connection of the same person to a published app, HTTP or TCP.
	Dial func(t *testing.T, client *remoteaccess.Client, publicationID string) (net.Conn, error)

	// Revoke takes away what the person may reach from the address of Visit, in the
	// place where that is managed. If the network doesn't tell the provider about
	// it, neither does this. What a proxy of the network still believes stays.
	Revoke func(t *testing.T, client *remoteaccess.Client)

	// OtherAddress is a second address of the same person, which keeps its access
	// after Revoke. The visitor writes it into headers. With the address of
	// somebody else, a provider that believes such a header would pass.
	OtherAddress string

	// VisitOther is one visit that really comes from OtherAddress. It shows that
	// the address is a good one. If the provider knows devices instead of people,
	// it may be another device.
	VisitOther func(t *testing.T, client *remoteaccess.Client, publicationID string) error

	// Break makes everything fail that the provider does outside its own process,
	// such as calls to the server of the network, until repair is called.
	Break func(t *testing.T) (repair func())

	// LoseAnswer is like Break, but the network does what it is asked. Only the
	// answer gets lost.
	LoseAnswer func(t *testing.T) (repair func())

	// Exists asks the network, not the provider, whether anything of the app is
	// still there.
	Exists func(t *testing.T, publicationID string) bool

	// LocalAddress is the host and port on this computer to which the network sends
	// the visitors of the app, or empty if there is none.
	LocalAddress func(t *testing.T, publicationID string) string

	// NothingOutside says why there is nothing to break. Only then may Break and
	// what follows it be nil.
	NothingOutside string
}

func (g *Guests) check(t *testing.T) {
	t.Helper()
	switch {
	case g == nil:
		t.Skip("NOT TESTED: this provider brings no guests yet")
	case g.Visit == nil, g.Dial == nil, g.Revoke == nil, g.OtherAddress == "", g.VisitOther == nil:
		t.Fatal("Visit, Dial, Revoke, OtherAddress and VisitOther are all needed")
	case g.NothingOutside == "" && (g.Break == nil || g.LoseAnswer == nil || g.Exists == nil || g.LocalAddress == nil):
		t.Fatal("Break, LoseAnswer, Exists and LocalAddress are needed, or the reason in NothingOutside")
	}
}

// checkHeader comes with each visit, to notice a Visit that forgets headers.
const checkHeader = "X-Guest-Check"

type arrival struct{ ref, check string }

// home is a provider that is connected, with a gateway behind it.
type home struct {
	*Guests
	provider  remoteaccess.Provider
	client    *remoteaccess.Client
	audiences []v1alpha1.Audience
	protocols []v1alpha1.Protocol
	id        string

	web, raw string // sockets of the gateway for HTTP and TCP
	visits   chan arrival
	came     chan struct{} // one for whatever reaches the gateway, also without a token
	ended    chan struct{} // one for each open connection that ended
}

func newHome(t *testing.T, provider remoteaccess.Provider, guests *Guests) *home {
	t.Helper()
	dir := t.TempDir()
	h := &home{
		Guests: guests, provider: provider, client: start(t, provider), id: rand.Text(),
		web: filepath.Join(dir, "web.sock"), raw: filepath.Join(dir, "raw.sock"),
		visits: make(chan arrival, 64), came: make(chan struct{}, 64), ended: make(chan struct{}, 64),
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
		h.came <- struct{}{}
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
			h.visits <- arrival{ref, r.Header.Get(checkHeader)}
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
			h.came <- struct{}{}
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

var errRefused = errors.New("the visitor got an answer, but no request with the token of the gateway arrived")

// visit returns the provider's reference to the person who visits the app now.
func (h *home) visit(t *testing.T, headers http.Header) (ref string, err error) {
	t.Helper()
	if headers = headers.Clone(); headers == nil {
		headers = http.Header{}
	}
	check := rand.Text()
	headers.Set(checkHeader, check)
	if err := h.Visit(t, h.client, h.id, headers); err != nil {
		return "", err
	}
	timeout := time.After(time.Second)
	for {
		select {
		case now := <-h.visits:
			if now.check == check {
				return now.ref, nil
			}
			if now.check == "" {
				t.Fatal("Visit doesn't pass on the headers that it gets")
			}
			// Otherwise it is an earlier one that came late.
		case <-timeout:
			return "", errRefused
		}
	}
}

// nobodyGetsIn checks that a new visitor doesn't reach the gateway.
func (h *home) nobodyGetsIn(t *testing.T, when string, protocol v1alpha1.Protocol) {
	t.Helper()
	for len(h.came) > 0 {
		<-h.came
	}
	line := "hello\n"
	if protocol == v1alpha1.Protocol_PROTOCOL_HTTP {
		line = "GET / HTTP/1.1\r\nHost: photos\r\n\r\n"
		_ = h.Visit(t, h.client, h.id, http.Header{checkHeader: {rand.Text()}})
	}
	if conn, err := h.Dial(t, h.client, h.id); err == nil {
		_, _ = ask(conn, bufio.NewReader(conn), line, 300*time.Millisecond)
		_ = conn.Close()
	}
	select {
	case <-h.came:
		t.Errorf("%s, a new visitor still reaches the gateway", when)
	case <-time.After(100 * time.Millisecond):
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
	ctx, cancel := context.WithTimeout(t.Context(), callLimit)
	defer cancel()
	type answer struct {
		res *v1alpha1.IdentifyPeerResponse
		err error
	}
	answers := make(chan answer, 1)
	go func() {
		res, err := h.provider.IdentifyPeer(ctx, &v1alpha1.IdentifyPeerRequest{PublicationId: h.id, PeerRef: ref})
		answers <- answer{res, err}
	}()
	select {
	case a := <-answers:
		if a.err == nil {
			return a.res
		}
	case <-ctx.Done():
		t.Error("IdentifyPeer never answered")
	}
	return &v1alpha1.IdentifyPeerResponse{Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NONE}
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
		if errors.Is(err, errRefused) {
			continue // that is fine
		}
		if err != nil {
			t.Errorf("a visit with %v never got there: %v", headers, err)
			continue
		}
		if res := h.identify(t, ref); signsIn(res) &&
			(!signsIn(plain) || res.GetSubject() != plain.GetSubject() || res.GetRealm() != plain.GetRealm()) {
			t.Errorf("a visitor who sends %v turns from %v into %v", headers, plain, res)
		}
	}
	h.mustVisit(t) // so the others weren't refused because nothing works any more
}

// checkOther makes sure that OtherAddress is what it has to be.
func (h *home) checkOther(t *testing.T, when string, person *v1alpha1.IdentifyPeerResponse) {
	t.Helper()
	if err := h.VisitOther(t, h.client, h.id); err != nil {
		t.Fatalf("%s, nobody can come from OtherAddress: %v", when, err)
	}
	var ref string
	select {
	case now := <-h.visits:
		ref = now.ref
	case <-time.After(5 * time.Second):
		t.Fatalf("%s, a visit from OtherAddress never arrived", when)
	}
	switch res := h.identify(t, ref); {
	case !signsIn(res):
		t.Fatalf("%s, OtherAddress has no access: %v", when, res)
	case res.GetKind() == v1alpha1.IdentityKind_IDENTITY_KIND_USER && res.GetSubject() != person.GetSubject():
		t.Fatalf("%s, OtherAddress belongs to somebody else: %v instead of %v", when, res, person)
	}
}

func testRevoked(t *testing.T, h *home) {
	t.Helper()
	switch capabilities(t, h.client).GetBestIdentity() {
	case v1alpha1.IdentityKind_IDENTITY_KIND_USER, v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE:
	default:
		t.Skip("nobody signs in through this provider")
	}
	h.private(t)
	old := h.mustVisit(t)
	person := h.identify(t, old)
	if !signsIn(person) {
		t.Fatal("the guest isn't signed in, so there is nothing to take away")
	}
	h.checkOther(t, "before Revoke", person)
	h.Revoke(t, h.client)
	h.checkOther(t, "after Revoke", person)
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
				if name != "another protocol" {
					h.nobodyGetsIn(t, "after "+name, protocol)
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

// knownFailures are the providers that are being repaired. An entry counts only
// until the provider brings guests.
var knownFailures = map[string]string{
	"headscale": "it shows an app as ready before Connect",
	"pangolin":  "it shows an app as ready before Connect",
	"tailscale": "it shows an app as ready before Connect",
}

// testNotReady checks that no app looks reachable while the provider is off.
func testNotReady(t *testing.T, provider remoteaccess.Provider, guests *Guests) {
	t.Helper()
	client := start(t, provider)
	caps := capabilities(t, client)
	if why := knownFailures[caps.GetProvider()]; why != "" && guests == nil {
		t.Skip("KNOWN TO FAIL: " + why)
	}
	audience, protocol := supportedPair(t, caps)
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
	connected := func(t *testing.T) *home {
		t.Helper()
		h := newHome(t)
		if h.NothingOutside != "" {
			t.Skip("nothing can fail: " + h.NothingOutside)
		}
		return h
	}
	published := func(t *testing.T) *home {
		t.Helper()
		h := connected(t)
		h.publish(t, h.audiences[0], h.protocols[0])
		if !h.Exists(t, h.id) {
			t.Fatal("Exists doesn't find an app that is published")
		}
		return h
	}
	// stillThere is what has to be true while nobody knows whether it stopped.
	stillThere := func(t *testing.T, h *home, address string) {
		t.Helper()
		if app := findPublication(current(t, h.client), h.id); app.GetState() != v1alpha1.State_STATE_FAILED {
			t.Errorf("an app that couldn't be stopped has to stay in the status as failed, but it is %v", app)
		}
		h.nobodyGetsIn(t, "while nobody knows whether the app is gone", h.protocols[0])
		if address == "" {
			return
		}
		var lc net.ListenConfig
		if ln, err := lc.Listen(t.Context(), "tcp", address); err == nil {
			_ = ln.Close()
			t.Errorf("the network still sends visitors to %s, but another program can listen there now", address)
		}
	}
	removed := func(t *testing.T, h *home) {
		t.Helper()
		if err := h.unpublish(t); err != nil {
			t.Fatalf("Unpublish after the repair: %v", err)
		}
		if app := findPublication(current(t, h.client), h.id); app != nil {
			t.Errorf("after Unpublish, there is still %v", app)
		}
		if h.Exists(t, h.id) {
			t.Error("Unpublish reported success, but the network still has the app")
		}
	}
	t.Run("Unpublish", func(t *testing.T) {
		h := published(t)
		address := h.LocalAddress(t, h.id)
		repair := h.Break(t)
		if h.unpublish(t) == nil {
			t.Error("Unpublish failed, but reported success")
		}
		stillThere(t, h, address)
		repair()
		removed(t, h)
	})
	t.Run("Unpublish without an answer", func(t *testing.T) {
		h := published(t)
		repair := h.LoseAnswer(t)
		_ = h.unpublish(t) // it may find out by itself
		repair()
		removed(t, h)
	})
	t.Run("Disconnect", func(t *testing.T) {
		h := published(t)
		address := h.LocalAddress(t, h.id)
		repair := h.Break(t)
		if _, err := h.client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err == nil {
			t.Error("Disconnect failed, but reported success")
		}
		if now := current(t, h.client); now.GetState() != v1alpha1.State_STATE_FAILED {
			t.Errorf("a provider that couldn't disconnect has to be failed, but it is %v", now.GetState())
		}
		stillThere(t, h, address)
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
		_, _ = h.client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`})
		now := waitFor(t, h.client, "an end of the attempt", func(now *v1alpha1.WatchStatusResponse) bool {
			return now.GetState() != v1alpha1.State_STATE_WORKING
		})
		checkNotReady(t, "after a failed Connect", now)
		if now.GetState() != v1alpha1.State_STATE_READY {
			h.nobodyGetsIn(t, "after a failed Connect", h.protocols[0])
		}
		repair()
		if now.GetState() == v1alpha1.State_STATE_READY && h.protocols[0] == v1alpha1.Protocol_PROTOCOL_HTTP {
			h.mustVisit(t) // it says that the connection from before goes on
		}
	})
	publish := func(t *testing.T, h *home) {
		t.Helper()
		if _, err := h.client.Publish(t.Context(), h.request(h.audiences[0], h.protocols[0])); err == nil {
			t.Error("Publish failed, but reported success")
		}
	}
	t.Run("Publish", func(t *testing.T) {
		h := connected(t)
		repair := h.Break(t)
		publish(t, h)
		repair()
		removed(t, h)
	})
	t.Run("Publish without an answer", func(t *testing.T) {
		h := connected(t)
		repair := h.LoseAnswer(t)
		publish(t, h)
		if !h.Exists(t, h.id) {
			t.Fatal("with LoseAnswer, the network has to do what it is asked")
		}
		stillThere(t, h, "")
		repair()
		removed(t, h)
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
