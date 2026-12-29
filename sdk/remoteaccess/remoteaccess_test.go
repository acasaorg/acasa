// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func startInProcess(t *testing.T, provider remoteaccess.Provider) *remoteaccess.Client {
	t.Helper()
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
	client, err := remoteaccess.DialUnix(ctx, socket)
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

func publish(t *testing.T, client *remoteaccess.Client, id string, audience v1alpha1.Audience) {
	t.Helper()
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: id, Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP,
		Target: "/tmp/gateway.sock", Audience: audience,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestIdentityKindsAndInternetDowngrade(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	client := startInProcess(t, provider)
	const privateID = "private-app"
	const internetID = "internet-app"
	publish(t, client, privateID, v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	publish(t, client, internetID, v1alpha1.Audience_AUDIENCE_INTERNET)

	provider.seedPeer(privateID, "user", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		DisplayName: "Maria", Email: "maria@example.com", Realm: "ts:fixed", MustMatch: "maria",
	})
	provider.seedPeer(privateID, "device", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE, Subject: "device-key",
		DisplayName: "Phone", Realm: "wg:server-key",
	})
	provider.seedPeer(privateID, "name", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY, Subject: "must-clear",
		DisplayName: "Guest", Email: "guest@example.com", Realm: "must-clear", MustMatch: "must-clear",
	})
	provider.seedPeer(privateID, "empty", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "", Realm: "ts:fixed",
	})
	provider.seedPeer(internetID, "user", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		DisplayName: "Maria", Email: "maria@example.com", Realm: "ts:fixed", MustMatch: "maria",
	})
	provider.seedPeer(internetID, "bare", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-2", Realm: "ts:fixed",
	})

	res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: privateID, PeerRef: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_USER || res.GetSubject() != "user-1" ||
		res.GetRealm() != "ts:fixed" || res.GetMustMatch() != "maria" {
		t.Fatalf("private user identity changed: %v", res)
	}

	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: privateID, PeerRef: "device"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE || res.GetSubject() != "device-key" ||
		res.GetRealm() != "wg:server-key" {
		t.Fatalf("private device identity changed: %v", res)
	}

	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: privateID, PeerRef: "name"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY ||
		res.GetDisplayName() != "Guest" || res.GetEmail() != "guest@example.com" ||
		res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" {
		t.Fatalf("name-only identity kept signing fields: %v", res)
	}

	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: privateID, PeerRef: "empty"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE || res.GetSubject() != "" || res.GetRealm() != "" {
		t.Fatalf("empty user ID was not treated as no identity: %v", res)
	}

	for _, ref := range []string{"forged", "relay", "unknown"} {
		res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: privateID, PeerRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
			res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" {
			t.Fatalf("caller %q got a usable identity: %v", ref, res)
		}
	}

	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: internetID, PeerRef: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY ||
		res.GetDisplayName() != "Maria" || res.GetEmail() != "maria@example.com" ||
		res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" {
		t.Fatalf("internet identity was not reduced to a name: %v", res)
	}

	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: internetID, PeerRef: "bare"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE || res.GetSubject() != "" {
		t.Fatalf("bare internet identity was not removed: %v", res)
	}
}

func TestGatewayTokenThroughProvider(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	client := startInProcess(t, provider)
	if !errors.Is(provider.forwardHeaders(http.Header{}, "peer"), remoteaccess.ErrNoGatewayToken) {
		t.Fatal("forwarding before SetGatewayToken was not refused")
	}
	oldToken := rand.Text()
	newToken := rand.Text()
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: oldToken}); err != nil {
		t.Fatal(err)
	}
	headers := http.Header{
		"X-Forwarded-For": {"203.0.113.1"},
		"Remote-User":     {"admin"},
		"Forwarded":       {"for=203.0.113.1"},
	}
	if err := provider.forwardHeaders(headers, "peer-old"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"X-Forwarded-For", "Remote-User", "Forwarded"} {
		if headers.Get(name) != "" {
			t.Errorf("%s was not stripped", name)
		}
	}
	if headers.Get(remoteaccess.HeaderGatewayToken) != oldToken {
		t.Fatal("forwarded headers do not carry the first token")
	}
	if ref, ok := provider.verifyHeaders(headers); !ok || ref != "peer-old" {
		t.Fatalf("first token did not verify: %q %v", ref, ok)
	}
	if _, err := client.SetGatewayToken(t.Context(), &v1alpha1.SetGatewayTokenRequest{Token: newToken}); err != nil {
		t.Fatal(err)
	}
	if _, ok := provider.verifyHeaders(headers); ok {
		t.Fatal("old token still verifies after rotation")
	}
	if err := provider.forwardHeaders(headers, "peer-new"); err != nil {
		t.Fatal(err)
	}
	if headers.Get(remoteaccess.HeaderGatewayToken) != newToken {
		t.Fatal("forwarded headers were not updated to the new token")
	}
	if ref, ok := provider.verifyHeaders(headers); !ok || ref != "peer-new" {
		t.Fatalf("new token did not verify: %q %v", ref, ok)
	}
}

func TestSocketPermissionsAndStaleCleanup(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	ctx, cancel := context.WithCancel(t.Context())
	socket := filepath.Join(t.TempDir(), "default.sock")
	done := make(chan error, 1)
	go func() { done <- remoteaccess.Serve(ctx, socket, provider) }()

	dialCtx, dialCancel := context.WithTimeout(ctx, 5*time.Second)
	client, err := remoteaccess.DialUnix(dialCtx, socket)
	dialCancel()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if _, err := client.GetCapabilities(t.Context(), &v1alpha1.GetCapabilitiesRequest{}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("default socket mode is %04o, want 0600", got)
	}
	_ = client.Close()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not stop after cancel")
	}

	socket660 := filepath.Join(t.TempDir(), "group.sock")
	ctx660, cancel660 := context.WithCancel(t.Context())
	go func() {
		done <- remoteaccess.ServeWithOptions(ctx660, socket660, provider, remoteaccess.ServeConfig{SocketMode: 0o660})
	}()
	dialCtx, dialCancel = context.WithTimeout(ctx660, 5*time.Second)
	client, err = remoteaccess.DialUnix(dialCtx, socket660)
	dialCancel()
	if err != nil {
		cancel660()
		t.Fatal(err)
	}
	_ = client.Close()
	info, err = os.Stat(socket660)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o660 {
		t.Fatalf("configured socket mode is %04o, want 0660", got)
	}
	cancel660()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeWithOptions returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ServeWithOptions did not stop after cancel")
	}

	stale := filepath.Join(t.TempDir(), "stale.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: stale, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	ln2, err := remoteaccess.ListenUnix(t.Context(), stale, 0o600)
	if err != nil {
		t.Fatalf("stale socket was not replaced: %v", err)
	}
	_ = ln2.Close()
}

func TestListenUnixRefusesUnsafePaths(t *testing.T) {
	ctx := t.Context()
	for _, mode := range []os.FileMode{0o644, 0o666, 0o777} {
		socket := filepath.Join(t.TempDir(), "bad.sock")
		if _, err := remoteaccess.ListenUnix(ctx, socket, mode); err == nil {
			t.Fatalf("socket mode %04o was accepted", mode)
		}
	}

	regular := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteaccess.ListenUnix(ctx, regular, 0o600); err == nil {
		t.Fatal("a regular file was accepted as a socket")
	}
	data, err := os.ReadFile(regular)
	if err != nil || string(data) != "keep" {
		t.Fatal("regular file was changed or removed")
	}

	link := filepath.Join(t.TempDir(), "link.sock")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	if _, err := remoteaccess.ListenUnix(ctx, link, 0o600); err == nil {
		t.Fatal("a symlink was accepted as a socket")
	}
	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("symlink was changed or removed")
	}

	live := filepath.Join(t.TempDir(), "live.sock")
	first, err := remoteaccess.ListenUnix(ctx, live, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Close() }()
	_, err = remoteaccess.ListenUnix(ctx, live, 0o600)
	if err == nil || !strings.Contains(err.Error(), "already listens") {
		t.Fatalf("second listener error is %v", err)
	}
}

func TestDialUnixRespectsContext(t *testing.T) {
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := remoteaccess.DialUnix(canceled, filepath.Join(t.TempDir(), "x.sock")); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled dial returned %v", err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if _, err := remoteaccess.DialUnix(ctx, filepath.Join(t.TempDir(), "missing.sock")); err == nil {
		t.Fatal("dialing a missing socket succeeded")
	}
}

func TestServeStopsStreamingWhenStopTimeoutEnds(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	socket := filepath.Join(t.TempDir(), "stream.sock")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- remoteaccess.ServeWithOptions(ctx, socket, provider, remoteaccess.ServeConfig{
			StopTimeout: 100 * time.Millisecond,
		})
	}()
	dialCtx, dialCancel := context.WithTimeout(ctx, 5*time.Second)
	client, err := remoteaccess.DialUnix(dialCtx, socket)
	dialCancel()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stream, err := client.WatchStatus(t.Context(), &v1alpha1.WatchStatusRequest{})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		cancel()
		t.Fatal(err)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve waited forever for an open stream")
	}
	if _, err := stream.Recv(); status.Code(err) == codes.OK {
		t.Fatal("open stream survived forced stop")
	}
	_ = client.Close()
}

func TestGatewayTokenConcurrentRotationAndDuplicateHeaders(t *testing.T) {
	var token remoteaccess.GatewayToken
	if err := token.Set(rand.Text()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range 200 {
				if i%10 == 0 {
					token.Clear()
				}
				_ = token.Set(rand.Text())
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				h := http.Header{}
				if err := token.ForwardHeaders(h, "peer"); err == nil {
					_, _ = token.VerifyForwardHeaders(h)
				}
				_ = token.Check("wrong")
			}
		}()
	}
	wg.Wait()

	valid := rand.Text()
	if err := token.Set(valid); err != nil {
		t.Fatal(err)
	}
	dupToken := http.Header{
		remoteaccess.HeaderGatewayToken: {valid, "other"},
		remoteaccess.HeaderPeerRef:      {"peer-1"},
	}
	if _, ok := token.VerifyForwardHeaders(dupToken); ok {
		t.Fatal("duplicate gateway token header was accepted")
	}
	dupRef := http.Header{
		remoteaccess.HeaderGatewayToken: {valid},
		remoteaccess.HeaderPeerRef:      {"peer-1", "peer-2"},
	}
	if _, ok := token.VerifyForwardHeaders(dupRef); ok {
		t.Fatal("duplicate peer reference header was accepted")
	}
}

func TestIdentifyPeerRejectsZeroSubjectAndTCP(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	client := startInProcess(t, provider)

	const httpID = "http-app"
	const tcpID = "tcp-app"
	publish(t, client, httpID, v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: tcpID, Name: "ssh", Protocol: v1alpha1.Protocol_PROTOCOL_TCP,
		Target: "/tmp/gateway.sock", Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}

	provider.seedPeer(httpID, "zero", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "0",
		DisplayName: "Zero", Realm: "ts:fixed", MustMatch: "zero",
	})
	provider.seedPeer(httpID, "padded-zero", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: " 0 ",
		DisplayName: "Zero", Realm: "ts:fixed", MustMatch: "zero",
	})
	provider.seedPeer(httpID, "spaces", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE, Subject: "   ",
		Realm: "wg:key",
	})
	provider.seedPeer(httpID, "blank-realm", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		Realm: "  ",
	})
	provider.seedPeer(tcpID, "user", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		DisplayName: "Maria", Email: "maria@example.com", Realm: "ts:fixed", MustMatch: "maria",
	})

	for _, ref := range []string{"zero", "padded-zero", "spaces", "blank-realm"} {
		res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: httpID, PeerRef: ref})
		if err != nil {
			t.Fatal(err)
		}
		if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
			res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" ||
			res.GetDisplayName() != "" || res.GetEmail() != "" {
			t.Errorf("%s: got %v, want NONE with all fields cleared", ref, res)
		}
	}

	res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: tcpID, PeerRef: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
		res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" ||
		res.GetDisplayName() != "" || res.GetEmail() != "" {
		t.Fatalf("TCP publication returned identity: %v", res)
	}

	// Unknown and unpublished publication IDs must fail closed to NONE.
	const unknownID = "never-published"
	provider.seedPeer(unknownID, "user", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		DisplayName: "Maria", Email: "maria@example.com", Realm: "ts:fixed", MustMatch: "maria",
	})
	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: unknownID, PeerRef: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
		res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" ||
		res.GetDisplayName() != "" || res.GetEmail() != "" {
		t.Fatalf("unknown publication returned identity: %v", res)
	}

	const tempInternetID = "temp-internet"
	publish(t, client, tempInternetID, v1alpha1.Audience_AUDIENCE_INTERNET)
	provider.seedPeer(tempInternetID, "user", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1",
		DisplayName: "Maria", Email: "maria@example.com", Realm: "ts:fixed", MustMatch: "maria",
	})
	if _, err := client.Unpublish(t.Context(), &v1alpha1.UnpublishRequest{Id: tempInternetID}); err != nil {
		t.Fatal(err)
	}
	res, err = client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: tempInternetID, PeerRef: "user"})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE ||
		res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" ||
		res.GetDisplayName() != "" || res.GetEmail() != "" {
		t.Fatalf("unpublished internet publication returned identity: %v", res)
	}
}

// Somebody else can get an address or a name later, so neither is permanent.
func TestAnAddressOrNameIsNoPermanentID(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	client := startInProcess(t, provider)
	publish(t, client, "app", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	for _, kind := range []v1alpha1.IdentityKind{v1alpha1.IdentityKind_IDENTITY_KIND_USER, v1alpha1.IdentityKind_IDENTITY_KIND_DEVICE} {
		for _, peer := range []*v1alpha1.IdentifyPeerResponse{
			{Subject: "maria@example.com"},
			{Subject: "somebody@example.com", DisplayName: "Maria", Email: "maria@example.com"},
			{Subject: "Maria", DisplayName: "maria "},
			{Subject: "maria.pop", Email: "Maria.Pop"},
		} {
			peer.Kind, peer.Realm, peer.MustMatch = kind, "ts:fixed", "maria"
			provider.seedPeer("app", "maria", peer)
			res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "app", PeerRef: "maria"})
			if err != nil {
				t.Fatal(err)
			}
			want := v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY
			if peer.GetDisplayName() == "" && peer.GetEmail() == "" {
				want = v1alpha1.IdentityKind_IDENTITY_KIND_NONE
			}
			if res.GetKind() != want || res.GetSubject() != "" || res.GetRealm() != "" || res.GetMustMatch() != "" {
				t.Errorf("%v became %v", peer, res)
			}
		}
	}
}
