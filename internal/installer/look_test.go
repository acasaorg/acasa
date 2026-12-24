package installer

import (
	"strings"
	"testing"
)

func TestGroupMembers(t *testing.T) {
	const groups = "root:x:0:\nacasa-old:x:7:eve\nacasa:x:8:dan,acasa,bob\nempty:x:9:\n"
	const users = "root:x:0:0::/:/bin/sh\nacasa:x:5:8::/:/bin/false\ncarl:x:6:8::/:/bin/sh\nbob:x:7:8::/:/bin/sh\n"
	for name, want := range map[string]string{"acasa": "bob carl dan", "empty": "", "old": "-"} {
		others, found := groupMembers(groups, users, name)
		if !found {
			others = []string{"-"}
		}
		if got := strings.Join(others, " "); got != want {
			t.Errorf("%s has %q", name, got)
		}
	}
}
