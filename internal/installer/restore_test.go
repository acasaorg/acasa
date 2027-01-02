package installer

import (
	"testing"

	"github.com/acasaorg/acasa/internal/release"
)

func TestWhoIsAnAdminAfterARestore(t *testing.T) {
	type before = release.Before
	for name, c := range map[string]struct {
		now      []string
		waiting  bool
		restored []string
		before   *before
		want     Admins
	}{
		"the same admin":                 {[]string{"ana"}, false, []string{"ana", "ion"}, nil, Stay},
		"one of two":                     {[]string{"ana", "dan"}, false, []string{"dan"}, nil, Stay},
		"a new server":                   {nil, true, []string{"ana"}, nil, NewCode},
		"another server":                 {[]string{"dan"}, false, []string{"ana"}, nil, Leave},
		"a backup without an admin":      {[]string{"ana"}, false, nil, nil, Leave},
		"lost credentials":               {nil, false, []string{"ana"}, nil, Leave},
		"undo, the admins had to go":     {[]string{"ana"}, false, []string{"dan"}, &before{State: true, Admins: "ready"}, Return},
		"undo before anybody claimed it": {nil, true, []string{"dan"}, &before{State: true, Admins: "ready"}, Return},
		"undo, the admins stayed":        {[]string{"ana"}, false, []string{"ana"}, &before{Admins: "ready"}, Stay},
		"undo a new server":              {[]string{"ana"}, false, nil, &before{State: true, Admins: "waiting"}, Leave},
		"undo to a server without owner": {[]string{"ana"}, false, nil, &before{Admins: "waiting"}, Leave},
	} {
		r := Restore{admins: c.now, waiting: c.waiting}
		if got := r.Plan(c.restored, c.before); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
}
