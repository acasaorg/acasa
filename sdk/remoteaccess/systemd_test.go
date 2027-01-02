// SPDX-License-Identifier: AGPL-3.0-or-later

package remoteaccess

import "testing"

func TestListenSystemdWantsItsOwnSocket(t *testing.T) {
	for _, c := range []struct{ pid, fds string }{{"", ""}, {"1", "1"}} {
		t.Setenv("LISTEN_PID", c.pid)
		t.Setenv("LISTEN_FDS", c.fds)
		if ln, err := ListenSystemd(); err == nil {
			_ = ln.Close()
			t.Errorf("%+v was accepted", c)
		}
	}
}
