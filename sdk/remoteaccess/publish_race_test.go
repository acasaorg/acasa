// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"context"
	"errors"
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// slowProvider stops in the middle of a call when a test asks for it.
type slowProvider struct {
	*fakeProvider
	publishing, identifying func() error
}

func (p *slowProvider) Publish(ctx context.Context, req *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error) {
	res, err := p.fakeProvider.Publish(ctx, req)
	p.seedVisitor() // who comes now, to the new audience
	if p.publishing != nil {
		err = errors.Join(err, p.publishing())
	}
	return res, err
}

func (p *slowProvider) IdentifyPeer(ctx context.Context, req *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error) {
	res, err := p.fakeProvider.IdentifyPeer(ctx, req)
	if p.identifying != nil {
		err = errors.Join(err, p.identifying())
	}
	return res, err
}

func (p *slowProvider) seedVisitor() {
	p.seedPeer("app", "visitor", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "user-1", DisplayName: "Maria", Realm: "ts:fixed",
	})
}

func startSlow(t *testing.T) (*slowProvider, *remoteaccess.Client) {
	t.Helper()
	p := &slowProvider{fakeProvider: newFakeProvider(fakeOptions{})}
	client := startInProcess(t, p)
	publish(t, client, "app", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	return p, client
}

func request(audience v1alpha1.Audience) *v1alpha1.PublishRequest {
	return &v1alpha1.PublishRequest{
		Id: "app", Name: "photos", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Target: "/tmp/gateway.sock", Audience: audience,
	}
}

func kindOf(t *testing.T, client *remoteaccess.Client) v1alpha1.IdentityKind {
	t.Helper()
	res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "app", PeerRef: "visitor"})
	if err != nil {
		t.Fatal(err)
	}
	return res.GetKind()
}

// The provider may let in the internet before Publish returns.
func TestNoIdentityWhileAnAppBecomesPublic(t *testing.T) {
	p, client := startSlow(t)
	open, finish := make(chan struct{}), make(chan struct{})
	p.publishing = func() error { close(open); <-finish; return nil }
	done := make(chan error, 1)
	go func() {
		_, err := client.Publish(t.Context(), request(v1alpha1.Audience_AUDIENCE_INTERNET))
		done <- err
	}()
	<-open
	got := kindOf(t, client)
	close(finish)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("a visitor from the internet is %v", got)
	}
}

func TestNoIdentityWhenAnAppBecamePublicMeanwhile(t *testing.T) {
	p, client := startSlow(t)
	asked, answer := make(chan struct{}), make(chan struct{})
	p.identifying = func() error { close(asked); <-answer; return nil }
	kind := make(chan v1alpha1.IdentityKind, 1)
	go func() {
		res, _ := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "app", PeerRef: "visitor"})
		kind <- res.GetKind()
	}()
	<-asked
	publish(t, client, "app", v1alpha1.Audience_AUDIENCE_INTERNET)
	close(answer)
	if got := <-kind; got != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("a visitor from the internet is %v", got)
	}
}

func TestNoIdentityAfterPublishingFailedHalfway(t *testing.T) {
	p, client := startSlow(t)
	p.publishing = func() error { return errors.New("broken") }
	if _, err := client.Publish(t.Context(), request(v1alpha1.Audience_AUDIENCE_INTERNET)); err == nil {
		t.Fatal("the error is lost")
	}
	if got := kindOf(t, client); got != v1alpha1.IdentityKind_IDENTITY_KIND_NAME_ONLY {
		t.Fatalf("a visitor who may be from the internet is %v", got)
	}
	p.publishing = nil
	publish(t, client, "app", v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK)
	if got := kindOf(t, client); got != v1alpha1.IdentityKind_IDENTITY_KIND_USER {
		t.Fatalf("after it is private again, a person is %v", got)
	}
}
