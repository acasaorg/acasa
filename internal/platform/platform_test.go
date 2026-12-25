package platform

import (
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	for text, want := range map[string]struct {
		System
		supported bool
	}{
		"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nID=debian\nVERSION_ID=\"13\"\n": {System{"debian", "13", "Debian GNU/Linux 13 (trixie)"}, true},
		"NAME=\"Ubuntu\"\nVERSION_ID=\"26.04\"\nID=ubuntu\nID_LIKE=debian\n":           {System{"ubuntu", "26.04", "ubuntu 26.04"}, true},
		"ID=ubuntu\nVERSION_ID=\"24.04\"\n":                                            {System{"ubuntu", "24.04", "ubuntu 24.04"}, false},
		"ID=ubuntu\nVERSION_ID=\"25.10\"\n":                                            {System{"ubuntu", "25.10", "ubuntu 25.10"}, false},
		"ID=arch\n":                                                                    {System{"arch", "", "arch"}, false},
		"":                                                                             {System{}, false},
	} {
		got, err := parse(strings.NewReader(text))
		if err != nil || got != want.System || got.Supported() != want.supported {
			t.Errorf("%q: got %+v, supported %v, %v", text, got, got.Supported(), err)
		}
	}
}
