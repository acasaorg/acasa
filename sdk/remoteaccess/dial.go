// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import (
	"context"
	"errors"
	"fmt"

	"google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials/insecure"

	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Client is a thin client for a remote access provider plugin.
type Client struct {
	v1alpha1.RemoteAccessProviderClient
	conn *grpc.ClientConn
}

// DialUnix connects to a provider plugin listening on a Unix socket and waits
// until the gRPC connection is ready or ctx ends.
func DialUnix(ctx context.Context, socketPath string, opts ...grpc.DialOption) (*Client, error) {
	if socketPath == "" {
		return nil, errors.New("remoteaccess: socket path must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dialOpts := append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())}, opts...)
	conn, err := grpc.NewClient("unix:"+socketPath, dialOpts...)
	if err != nil {
		return nil, err
	}
	conn.Connect()
	for {
		state := conn.GetState()
		if state == connectivity.Ready {
			return &Client{RemoteAccessProviderClient: v1alpha1.NewRemoteAccessProviderClient(conn), conn: conn}, nil
		}
		if !conn.WaitForStateChange(ctx, state) {
			_ = conn.Close()
			return nil, fmt.Errorf("remoteaccess: connect to %s: %w", socketPath, ctx.Err())
		}
	}
}

// Close closes the connection to the provider.
func (c *Client) Close() error {
	if c == nil || c.conn == nil {
		return nil
	}
	return c.conn.Close()
}
