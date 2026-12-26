// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"net"
	"net/http"
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func runConformance(t *testing.T, opts fakeOptions, bug string) {
	t.Helper()
	var fake *fakeProvider // of the test that runs now
	conformance.Run(t, func(*testing.T) remoteaccess.Provider {
		fake = newFakeProvider(opts)
		fake.bug = bug
		return fake
	}, &conformance.Guests{
		Visit: func(t *testing.T, _ *remoteaccess.Client, id string, headers http.Header) error {
			t.Helper()
			return fake.visit(t.Context(), id, headers)
		},
		Dial: func(t *testing.T, _ *remoteaccess.Client, id string) (net.Conn, error) {
			t.Helper()
			return fake.comeIn(t.Context(), id)
		},
		Revoke: func(*testing.T, *remoteaccess.Client) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			delete(fake.access, mariasAddress)
		},
		OtherAddress: evesAddress,
		Break: func(*testing.T) func() {
			set := func(broken bool) {
				fake.mu.Lock()
				defer fake.mu.Unlock()
				fake.broken = broken
			}
			set(true)
			return func() { set(false) }
		},
	})
}

func TestContractFullFake(t *testing.T) {
	runConformance(t, fakeOptions{managesDevices: true}, "")
}

func TestContractPrivateOnlyFake(t *testing.T) {
	runConformance(t, fakeOptions{
		audiences: []v1alpha1.Audience{
			v1alpha1.Audience_AUDIENCE_PRIVATE_NETWORK,
		},
		protocols: []v1alpha1.Protocol{
			v1alpha1.Protocol_PROTOCOL_HTTP,
		},
		managesDevices: false,
	}, "")
}
