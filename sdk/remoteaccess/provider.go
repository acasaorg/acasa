// SPDX-License-Identifier: Apache-2.0

// Package remoteaccess implements the remote_access.v1alpha1 plugin contract.
// It is Apache-2.0 and must never import github.com/acasaorg/acasa/internal.
package remoteaccess

import (
	"context"

	"google.golang.org/grpc"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Provider is implemented by a remote access plugin. The server adapter adds
// the contract guardrails before every call reaches it.
//
// When Publish changes the audience of an app, the provider forgets every
// reference that it gave out for that app before. Otherwise a visitor from the
// internet could count as somebody from the private network.
//
// Publish and Unpublish of different apps may run at the same time. A provider
// that lets them wait checks the context before it goes on.
type Provider interface {
	GetCapabilities(context.Context, *v1alpha1.GetCapabilitiesRequest) (*v1alpha1.GetCapabilitiesResponse, error)
	SetGatewayToken(context.Context, *v1alpha1.SetGatewayTokenRequest) (*v1alpha1.SetGatewayTokenResponse, error)
	Connect(context.Context, *v1alpha1.ConnectRequest) (*v1alpha1.ConnectResponse, error)
	Disconnect(context.Context, *v1alpha1.DisconnectRequest) (*v1alpha1.DisconnectResponse, error)
	WatchStatus(context.Context, *v1alpha1.WatchStatusRequest, func(*v1alpha1.WatchStatusResponse) error) error
	Publish(context.Context, *v1alpha1.PublishRequest) (*v1alpha1.PublishResponse, error)
	Unpublish(context.Context, *v1alpha1.UnpublishRequest) (*v1alpha1.UnpublishResponse, error)
	IdentifyPeer(context.Context, *v1alpha1.IdentifyPeerRequest) (*v1alpha1.IdentifyPeerResponse, error)
	MakeDevice(context.Context, *v1alpha1.MakeDeviceRequest) (*v1alpha1.MakeDeviceResponse, error)
	SetDevices(context.Context, *v1alpha1.SetDevicesRequest) (*v1alpha1.SetDevicesResponse, error)
}

// Register adds the guarded server for provider to a gRPC server.
func Register(registrar grpc.ServiceRegistrar, provider Provider) {
	v1alpha1.RegisterRemoteAccessProviderServer(registrar, newServer(provider))
}
