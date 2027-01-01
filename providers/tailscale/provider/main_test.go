package provider

import (
	"os"
	"testing"

	"tailscale.com/net/netns"
)

// TestMain lets the nodes in these tests reach the test servers on 127.0.0.1.
//
// A node that may not set a socket mark, so one without root, ties its UDP
// socket to the network card of the default route. From there it can't reach
// 127.0.0.1, and every start of a node waited 3 seconds for an answer from the
// test server before it went on without UDP. Only the tests switch this off:
// the program itself keeps the default.
func TestMain(m *testing.M) {
	netns.SetEnabled(false)
	os.Exit(m.Run())
}
