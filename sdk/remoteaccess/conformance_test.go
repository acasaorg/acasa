// SPDX-License-Identifier: Apache-2.0

package remoteaccess_test

import (
	"testing"

	"github.com/acasaorg/acasa/sdk/remoteaccess"
	"github.com/acasaorg/acasa/sdk/remoteaccess/conformance"
	v1alpha1 "github.com/acasaorg/acasa/sdk/remoteaccess/v1alpha1"
)

func runConformance(t *testing.T, opts fakeOptions) {
	t.Helper()
	var fake *fakeProvider // of the test that runs now
	conformance.Run(t, func(*testing.T) remoteaccess.Provider {
		fake = newFakeProvider(opts)
		return fake
	}, func(t *testing.T, _ *remoteaccess.Client, id string) {
		t.Helper()
		fake.visit(t, id)
	})
}

func TestContractFullFake(t *testing.T) {
	runConformance(t, fakeOptions{managesDevices: true})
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
	})
}
