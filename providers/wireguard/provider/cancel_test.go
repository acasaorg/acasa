package provider_test

import (
	"context"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/acasaorg/acasa/providers/wireguard/provider"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// The caller may have given up while the call waited for another one.
func TestACancelledCallChangesNothing(t *testing.T) {
	p, err := provider.New(provider.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	published := func() (ids []string) {
		ctx, cancel := context.WithCancel(t.Context())
		_ = p.WatchStatus(ctx, nil, func(res *v1alpha1.WatchStatusResponse) error {
			for _, pub := range res.GetPublications() {
				ids = append(ids, pub.GetId())
			}
			cancel()
			return ctx.Err()
		})
		return ids
	}
	app := func(id string) *v1alpha1.PublishRequest {
		return &v1alpha1.PublishRequest{Id: id, Protocol: v1alpha1.Protocol_PROTOCOL_HTTP, Audience: v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK}
	}
	if _, err := p.Publish(t.Context(), app("photos")); err != nil {
		t.Fatal(err)
	}
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Publish(gone, app("notes")); status.Code(err) != codes.Canceled {
		t.Errorf("publishing returned %v", err)
	}
	if _, err := p.Unpublish(gone, &v1alpha1.UnpublishRequest{Id: "photos"}); status.Code(err) != codes.Canceled {
		t.Errorf("unpublishing returned %v", err)
	}
	if ids := published(); len(ids) != 1 || ids[0] != "photos" {
		t.Errorf("published now: %v", ids)
	}
}
