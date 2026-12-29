// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// acasad always watches the status, so stopping can't wait for that to end.
func TestStoppingEndsTheStatusFirst(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	socket := filepath.Join(t.TempDir(), "plugin.sock")
	done := make(chan error, 1)
	go func() {
		done <- remoteaccess.ServeWithOptions(ctx, socket, newFakeProvider(fakeOptions{}), remoteaccess.ServeConfig{StopTimeout: time.Minute})
	}()
	client, err := remoteaccess.DialUnix(t.Context(), socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	stream, err := client.WatchStatus(t.Context(), &v1alpha1.WatchStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it waits for the status to end")
	}
	if _, err := stream.Recv(); status.Code(err) != codes.Unavailable {
		t.Errorf("the stream ended with %v, want Unavailable", err)
	}
}

type failingStop struct{ *fakeProvider }

func (failingStop) Unpublish(context.Context, *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error) {
	return nil, errors.New("no answer from the network")
}

// Nobody knows who can still reach it.
func TestNobodySignsInToAnAppThatCouldntBeStopped(t *testing.T) {
	provider := newFakeProvider(fakeOptions{})
	client := startInProcess(t, failingStop{provider})
	if _, err := client.Publish(t.Context(), &v1alpha1.PublishRequest{
		Id: "app", Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
	}); err != nil {
		t.Fatal(err)
	}
	provider.seedPeer("app", "maria", &v1alpha1.IdentifyPeerResponse{
		Kind: v1alpha1.IdentityKind_IDENTITY_KIND_USER, Subject: "1001", Realm: "fake:realm",
	})
	if _, err := client.Unpublish(t.Context(), &v1alpha1.UnpublishRequest{Id: "app"}); err == nil {
		t.Error("Unpublish reported success")
	}
	res, err := client.IdentifyPeer(t.Context(), &v1alpha1.IdentifyPeerRequest{PublicationId: "app", PeerRef: "maria"})
	if err != nil || res.GetKind() != v1alpha1.IdentityKind_IDENTITY_KIND_NONE {
		t.Errorf("got %v, %v", res, err)
	}
}
