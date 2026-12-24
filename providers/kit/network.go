// Package kit is what all remote access providers share: the server for the
// contract, the way of a request to acasad, and the status. A provider only
// implements Network.
package kit

import (
	"context"
	"net"
	"net/http"

	remote "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

// Network is what differs between providers. Its methods may run side by side.
type Network interface {
	// Capabilities never change while the program runs.
	Capabilities() *remote.GetCapabilitiesResponse

	// Run connects and stays connected until ctx ends. The settings are JSON and
	// hold secrets, so no error may repeat them. It calls report after every
	// change. It returns an error only if trying again without an admin is
	// useless, and otherwise tries again itself.
	Run(ctx context.Context, settings []byte, report func(Status)) error

	// Publish opens one publication in the network. It is called only while Run
	// is in StateReady, and again after each new connection. Closing the listener
	// ends the publication. It refuses, rather than reach more people than asked.
	Publish(ctx context.Context, p *remote.PublishRequest) (Opened, error)

	// Caller returns an opaque reference to whoever sent a request, or "". The
	// connection is the one that the listener returned.
	Caller(publicationID string, c net.Conn, r *http.Request) string

	// Identify says who a reference is, and asks anew each time. An error means
	// that nobody is identified.
	Identify(ctx context.Context, publicationID, caller string) (*remote.IdentifyPeerResponse, error)
}

// Opened is a publication that people can reach.
type Opened struct {
	Listener net.Listener
	URLs     []string
}

// Status is the state of the whole connection.
type Status struct {
	State     remote.State
	ActionURL string // secret. Never logged
	ErrorCode string
	Realm     string
}

// DeviceManager is a Network that decides itself which devices come in.
type DeviceManager interface {
	Network
	MakeDevice(ctx context.Context, number uint32) (*remote.MakeDeviceResponse, error)
	SetDevices(ctx context.Context, devices []*remote.Device) error
}

// Error is a problem with a code that acasa turns into a sentence.
type Error struct{ Code string }

func (e *Error) Error() string { return e.Code }
