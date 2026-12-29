// SPDX-License-Identifier: AGPL-3.0-or-later

// Package conformance holds the reusable contract tests for remote access
// providers. A provider runs Run against a fresh Provider in its own tests.
package conformance

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Run tests a provider against the remote_access.v1alpha1 contract. The
// factory must return a new, unconnected provider for each call.
//
// Without guests, everything about visitors, open connections and failures is
// skipped.
func Run(t *testing.T, newProvider func(t *testing.T) remoteaccess.Provider, guests *Guests) {
	t.Helper()
	if newProvider == nil {
		t.Fatal("conformance: newProvider is nil")
	}
	t.Run("gateway token helper", testGatewayTokenHelper)
	t.Run("GetCapabilities", func(t *testing.T) {
		client := start(t, newProvider(t))
		testGetCapabilities(t, client)
	})
	t.Run("SetGatewayToken", func(t *testing.T) {
		client := start(t, newProvider(t))
		testSetGatewayToken(t, client)
	})
	t.Run("Connect and Disconnect", func(t *testing.T) {
		client := start(t, newProvider(t))
		testConnect(t, client)
	})
	t.Run("WatchStatus", func(t *testing.T) {
		client := start(t, newProvider(t))
		testWatchStatus(t, client)
	})
	t.Run("Publish guardrails and idempotency", func(t *testing.T) {
		client := start(t, newProvider(t))
		testPublish(t, client)
	})
	t.Run("IdentifyPeer unknown caller", func(t *testing.T) {
		client := start(t, newProvider(t))
		testIdentifyPeer(t, client)
	})
	t.Run("devices", func(t *testing.T) {
		client := start(t, newProvider(t))
		testDevices(t, client)
	})

	home := func(t *testing.T) *home {
		t.Helper()
		guests.check(t)
		return newHome(t, newProvider(t), guests)
	}
	t.Run("nothing is ready without Connect", func(t *testing.T) {
		testNotReady(t, newProvider(t), guests)
	})
	t.Run("permanent IDs", func(t *testing.T) { testPermanentID(t, home(t)) })
	t.Run("a changed audience", func(t *testing.T) { testChangedAudience(t, home(t)) })
	t.Run("addresses in headers of the visitor", func(t *testing.T) { testVisitorHeaders(t, home(t)) })
	t.Run("access taken away", func(t *testing.T) { testRevoked(t, home(t)) })
	t.Run("open connections", func(t *testing.T) { testOpenConnections(t, home) })
	t.Run("failures", func(t *testing.T) { testFailures(t, home) })
}

// callLimit is how long any call may take. Connect and the others return before
// slow work is done.
const callLimit = 10 * time.Second

// limited ends a call that hangs. That is always a mistake, also where the test
// expects an error.
func limited(t *testing.T) grpc.UnaryClientInterceptor {
	t.Helper()
	return func(ctx context.Context, method string, req, res any, conn *grpc.ClientConn, call grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		begin := time.Now()
		ctx, cancel := context.WithTimeout(ctx, callLimit)
		defer cancel()
		err := call(ctx, method, req, res, conn, opts...)
		if err != nil && (ctx.Err() != nil || time.Since(begin) >= callLimit) {
			t.Errorf("%s never answered", method)
		}
		return err
	}
}

func start(t *testing.T, provider remoteaccess.Provider) *remoteaccess.Client {
	t.Helper()
	if provider == nil {
		t.Fatal("conformance: newProvider returned nil")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	socket := filepath.Join(t.TempDir(), "provider.sock")
	ln, err := remoteaccess.ListenUnix(ctx, socket, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	remoteaccess.Register(srv, provider)
	go func() { _ = srv.Serve(ln) }()
	client, err := remoteaccess.DialUnix(ctx, socket, grpc.WithUnaryInterceptor(limited(t)))
	if err != nil {
		srv.Stop()
		_ = ln.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = client.Close()
		srv.Stop()
		_ = ln.Close()
	})
	return client
}

func assertCode(t *testing.T, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Fatalf("got error %v (code %v), want %v", err, status.Code(err), want)
	}
}

func testGatewayTokenHelper(t *testing.T) {
	t.Helper()
	oldToken := rand.Text()
	newToken := rand.Text()
	var token remoteaccess.GatewayToken
	if token.Has() {
		t.Fatal("new token helper says it has a token")
	}
	if !errors.Is(token.ForwardHeaders(http.Header{}, "peer"), remoteaccess.ErrNoGatewayToken) {
		t.Fatal("forwarding before Set was not refused")
	}
	if !errors.Is(token.Set(""), remoteaccess.ErrEmptyGatewayToken) {
		t.Fatal("empty token was not refused")
	}
	if err := token.Set(oldToken); err != nil {
		t.Fatal(err)
	}
	if !token.Has() || !token.Check(oldToken) || token.Check(newToken) || token.Check("") {
		t.Fatal("token check does not match the configured token")
	}
	headers := http.Header{
		"X-Forwarded-For":          {"203.0.113.1"},
		"Forwarded":                {"for=203.0.113.1"},
		"Remote-User-Id":           {"admin"},
		"X-Acasa-Gateway-Token":    {"forged"},
		"X-Acasa-Peer-Ref":         {"forged-peer"},
		"X-Real-IP":                {"203.0.113.1"},
		"Proxy-Authorization":      {"Basic abc"},
		"X-Original-Forwarded-For": {"203.0.113.1"},
	}
	if err := token.ForwardHeaders(headers, "peer-1"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"X-Forwarded-For", "Forwarded", "Remote-User-Id", "X-Real-IP",
		"Proxy-Authorization", "X-Original-Forwarded-For",
	} {
		if headers.Get(name) != "" {
			t.Errorf("untrusted header %s was not stripped", name)
		}
	}
	if headers.Get(remoteaccess.HeaderGatewayToken) != oldToken {
		t.Error("forwarded request does not carry the gateway token")
	}
	if ref, ok := token.VerifyForwardHeaders(headers); !ok || ref != "peer-1" {
		t.Fatalf("verify got (%q, %v), want (peer-1, true)", ref, ok)
	}
	if err := token.Set(newToken); err != nil {
		t.Fatal(err)
	}
	if token.Check(oldToken) || !token.Check(newToken) {
		t.Fatal("rotating the token did not replace the old one")
	}
	if _, ok := token.VerifyForwardHeaders(headers); ok {
		t.Fatal("old forwarded header still verifies after rotation")
	}
	if err := token.ForwardHeaders(headers, "peer-2"); err != nil {
		t.Fatal(err)
	}
	if headers.Get(remoteaccess.HeaderGatewayToken) != newToken {
		t.Error("forwarded request was not updated to the new token")
	}
	if ref, ok := token.VerifyForwardHeaders(headers); !ok || ref != "peer-2" {
		t.Fatalf("verify after rotation got (%q, %v), want (peer-2, true)", ref, ok)
	}
	lower := http.Header{
		"x-forwarded-for": {"203.0.113.1"},
		"forwarded":       {"for=203.0.113.1"},
		"remote-email":    {"eve@example.com"},
		"x-acasa-token":   {"forged"},
	}
	remoteaccess.StripForwardHeaders(lower)
	if len(lower) != 0 {
		t.Fatalf("lowercase untrusted headers survived: %v", lower)
	}
	token.Clear()
	if token.Has() || token.Check(newToken) {
		t.Fatal("Clear kept the token")
	}
	if !errors.Is(token.ForwardHeaders(http.Header{}, "peer"), remoteaccess.ErrNoGatewayToken) {
		t.Fatal("forwarding after Clear was not refused")
	}
}

func testGetCapabilities(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	first, err := client.GetCapabilities(t.Context(), &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := client.GetCapabilities(t.Context(), &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(first, second) {
		t.Fatal("GetCapabilities changed while the provider was running")
	}
	if first.GetProvider() == "" {
		t.Fatal("capabilities have no provider name")
	}
	if schema := first.GetSettingsSchema(); schema != "" {
		var value any
		if err := json.Unmarshal([]byte(schema), &value); err != nil {
			t.Fatalf("settings_schema is not valid JSON: %v", err)
		}
		if _, ok := value.(map[string]any); !ok {
			t.Fatal("settings_schema is not a JSON object schema")
		}
	}
	if !hasUsableAudience(first.GetAudiences()) {
		t.Fatal("capabilities list no usable audience")
	}
	if !hasUsableProtocol(first.GetProtocols()) {
		t.Fatal("capabilities list no usable protocol")
	}
}

func hasUsableAudience(values []v1alpha1.Audience) bool {
	for _, value := range values {
		if value == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK || value == v1alpha1.Audience_AUDIENCE_INTERNET {
			return true
		}
	}
	return false
}

func hasUsableProtocol(values []v1alpha1.Protocol) bool {
	for _, value := range values {
		if value == v1alpha1.Protocol_PROTOCOL_HTTP || value == v1alpha1.Protocol_PROTOCOL_TCP {
			return true
		}
	}
	return false
}

func testSetGatewayToken(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	_, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{})
	assertCode(t, err, codes.InvalidArgument)
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: rand.Text()}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: rand.Text()}); err != nil {
		t.Fatalf("rotating the gateway token failed: %v", err)
	}
}

func testConnect(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	_, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: "{not json"})
	assertCode(t, err, codes.InvalidArgument)
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{"endpoint":"example"}`}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err != nil {
		t.Fatal(err)
	}
}

func testWatchStatus(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	caps := capabilities(t, client)
	audience, protocol := supportedPair(t, caps)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	messages := make(chan *v1alpha1.WatchStatusResponse, 64)
	errs := make(chan error, 1)
	go func() {
		for {
			message, recvErr := stream.Recv()
			if recvErr != nil {
				errs <- recvErr
				return
			}
			messages <- message
		}
	}()
	wait := func(what string, match func(*v1alpha1.WatchStatusResponse) bool) *v1alpha1.WatchStatusResponse {
		t.Helper()
		timer := time.NewTimer(5 * time.Second)
		defer timer.Stop()
		for {
			select {
			case message := <-messages:
				if match(message) {
					return message
				}
			case recvErr := <-errs:
				t.Fatalf("WatchStatus ended before %s: %v", what, recvErr)
			case <-timer.C:
				t.Fatalf("timed out waiting for %s", what)
			}
		}
	}
	drain := func() {
		for {
			select {
			case <-messages:
			default:
				return
			}
		}
	}

	initial := wait("initial snapshot", func(*v1alpha1.WatchStatusResponse) bool { return true })
	if initial.GetState() == v1alpha1.State_STATE_UNSPECIFIED {
		t.Fatal("initial status has no state")
	}

	drain()
	if _, err := client.Connect(t.Context(), &v1alpha1.ConnectRequest{Settings: `{}`}); err != nil {
		t.Fatal(err)
	}
	wait("status after Connect", func(message *v1alpha1.WatchStatusResponse) bool {
		return message.GetState() != initial.GetState() || message.GetRealm() != initial.GetRealm()
	})

	id := rand.Text()
	drain()
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: id, Name: "photos", Protocol: protocol, Target: "/tmp/gateway.sock", Audience: audience,
	}); err != nil {
		t.Fatal(err)
	}
	wait("publication in status", func(message *v1alpha1.WatchStatusResponse) bool {
		return findPublication(message, id) != nil
	})

	drain()
	if _, err := client.Unpublish(t.Context(), &v1alpha1.UnpublishRequest{Id: id}); err != nil {
		t.Fatal(err)
	}
	wait("publication removed", func(message *v1alpha1.WatchStatusResponse) bool {
		return findPublication(message, id) == nil
	})

	drain()
	if _, err := client.Disconnect(t.Context(), &v1alpha1.DisconnectRequest{}); err != nil {
		t.Fatal(err)
	}
	wait("offline status after Disconnect", func(message *v1alpha1.WatchStatusResponse) bool {
		return message.GetState() == v1alpha1.State_STATE_OFF
	})
}

func testPublish(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	caps := capabilities(t, client)
	audience, protocol := supportedPair(t, caps)

	id := rand.Text()
	base := func() *v1alpha1.PublishRequest {
		return &v1alpha1.PublishRequest{
			Id: id, Name: "photos", Protocol: protocol, Target: "/tmp/gateway.sock", Audience: audience,
		}
	}
	unspecifiedAudience := base()
	unspecifiedAudience.Audience = v1alpha1.Audience_AUDIENCE_UNSPECIFIED
	_, err := client.Publish(t.Context(), unspecifiedAudience)
	assertCode(t, err, codes.InvalidArgument)

	unspecifiedProtocol := base()
	unspecifiedProtocol.Protocol = v1alpha1.Protocol_PROTOCOL_UNSPECIFIED
	_, err = client.Publish(t.Context(), unspecifiedProtocol)
	assertCode(t, err, codes.InvalidArgument)

	unsupportedAudience := base()
	switch {
	case !containsAudience(caps.GetAudiences(), v1alpha1.Audience_AUDIENCE_INTERNET):
		unsupportedAudience.Audience = v1alpha1.Audience_AUDIENCE_INTERNET
	case !containsAudience(caps.GetAudiences(), v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK):
		unsupportedAudience.Audience = v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK
	default:
		unsupportedAudience.Audience = v1alpha1.Audience(99)
	}
	_, err = client.Publish(t.Context(), unsupportedAudience)
	assertCode(t, err, codes.InvalidArgument)

	unsupportedProtocol := base()
	switch {
	case !containsProtocol(caps.GetProtocols(), v1alpha1.Protocol_PROTOCOL_TCP):
		unsupportedProtocol.Protocol = v1alpha1.Protocol_PROTOCOL_TCP
	case !containsProtocol(caps.GetProtocols(), v1alpha1.Protocol_PROTOCOL_HTTP):
		unsupportedProtocol.Protocol = v1alpha1.Protocol_PROTOCOL_HTTP
	default:
		unsupportedProtocol.Protocol = v1alpha1.Protocol(99)
	}
	_, err = client.Publish(t.Context(), unsupportedProtocol)
	assertCode(t, err, codes.InvalidArgument)

	connect(t, client)
	first := base()
	first.Name = "first"
	if _, err := client.Publish(t.Context(), first); err != nil {
		t.Fatalf("valid Publish failed: %v", err)
	}
	update := base()
	update.Name = "second"
	update.Port = 8443
	if _, err := client.Publish(t.Context(), update); err != nil {
		t.Fatalf("idempotent Publish update failed: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	stream, err := client.WatchStatus(ctx, &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var statusMessage *v1alpha1.WatchStatusResponse
	for statusMessage == nil {
		message, recvErr := stream.Recv()
		if recvErr != nil {
			t.Fatalf("WatchStatus did not send a snapshot: %v", recvErr)
		}
		if findPublication(message, id) != nil {
			statusMessage = message
		}
	}
	count := 0
	for _, publication := range statusMessage.GetPublications() {
		if publication.GetId() == id {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("same publication ID appears %d times in status, want 1", count)
	}
}

func testIdentifyPeer(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	caps := capabilities(t, client)
	audience, protocol := supportedPair(t, caps)
	connect(t, client)
	id := rand.Text()
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: id, Name: "photos", Protocol: protocol, Target: "/tmp/gateway.sock", Audience: audience,
	}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{
			PublicationId: id, PeerRef: "unknown-" + rand.Text(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
			res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" {
			t.Fatalf("unknown caller got a usable identity: %v", res)
		}
	}
}

func testDevices(t *testing.T, client *remoteaccess.Client) {
	t.Helper()
	caps := capabilities(t, client)
	if !caps.GetManagesDevices() {
		_, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 7})
		assertCode(t, err, codes.Unimplemented)
		_, err = client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{})
		assertCode(t, err, codes.Unimplemented)
		return
	}
	made, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 7})
	if err != nil {
		t.Fatal(err)
	}
	if made.GetSubject() == "" || made.GetSettings() == "" {
		t.Fatalf("MakeDevice returned incomplete data: %v", made)
	}
	made2, err := client.MakeDevice(t.Context(), &v1alpha1.MakeDeviceRequest{Number: 8})
	if err != nil {
		t.Fatal(err)
	}
	if made2.GetSubject() == "" {
		t.Fatalf("second MakeDevice returned incomplete data: %v", made2)
	}
	second := made2.GetSubject()
	devices := []*v1alpha1.Device{
		{Subject: made.GetSubject(), Number: 7, PublicationIds: []string{"one"}},
		{Subject: second, Number: 8},
	}
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: devices}); err != nil {
		t.Fatal(err)
	}
	duplicateSubject := []*v1alpha1.Device{
		{Subject: made.GetSubject(), Number: 7},
		{Subject: made.GetSubject(), Number: 8},
	}
	_, err = client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: duplicateSubject})
	assertCode(t, err, codes.InvalidArgument)
	duplicateNumber := []*v1alpha1.Device{
		{Subject: made.GetSubject(), Number: 7},
		{Subject: second, Number: 7},
	}
	_, err = client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{Devices: duplicateNumber})
	assertCode(t, err, codes.InvalidArgument)
	if _, err := client.SetDevices(t.Context(), &v1alpha1.SetDevicesRequest{}); err != nil {
		t.Fatalf("clearing devices failed: %v", err)
	}
}

func capabilities(t *testing.T, client *remoteaccess.Client) *v1alpha1.GetCapabilitiesResponse {
	t.Helper()
	caps, err := client.GetCapabilities(t.Context(), &v1alpha1.GetCapabilitiesRequest{})
	if err != nil {
		t.Fatal(err)
	}
	return caps
}

func supportedPair(t *testing.T, caps *v1alpha1.GetCapabilitiesResponse) (v1alpha1.Audience, v1alpha1.Protocol) {
	t.Helper()
	var audience v1alpha1.Audience
	for _, value := range caps.GetAudiences() {
		if value == v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK || value == v1alpha1.Audience_AUDIENCE_INTERNET {
			audience = value
			break
		}
	}
	var protocol v1alpha1.Protocol
	for _, value := range caps.GetProtocols() {
		if value == v1alpha1.Protocol_PROTOCOL_HTTP || value == v1alpha1.Protocol_PROTOCOL_TCP {
			protocol = value
			break
		}
	}
	if audience == v1alpha1.Audience_AUDIENCE_UNSPECIFIED || protocol == v1alpha1.Protocol_PROTOCOL_UNSPECIFIED {
		t.Fatal("provider lists no usable audience and protocol")
	}
	return audience, protocol
}

func containsAudience(values []v1alpha1.Audience, want v1alpha1.Audience) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func containsProtocol(values []v1alpha1.Protocol, want v1alpha1.Protocol) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func findPublication(message *v1alpha1.WatchStatusResponse, id string) *v1alpha1.Publication {
	for _, publication := range message.GetPublications() {
		if publication.GetId() == id {
			return publication
		}
	}
	return nil
}
