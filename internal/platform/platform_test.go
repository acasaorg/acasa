package platform

import (
	"strings"
	"testing"
)

func TestSystemdVersion(t *testing.T) {
	for text, want := range map[string]int{
		"systemd 257 (257.9-1~deb13u1)\n+PAM +AUDIT": 257,
		"systemd 252 (252-79.el9_9.1.alma.1)":        252,
		"systemd 260~rc1 (260~rc1-1)":                260,
		"systemd 259.5":                              259,
		"":                                           0,
		"command not found":                          0,
	} {
		if got, err := systemdVersion(text); got != want || (err == nil) != (want > 0) {
			t.Errorf("%q: %d, %v", text, got, err)
		}
	}
}

func TestUfwBlocks(t *testing.T) {
	const active = "Status: active\n\nTo                         Action      From\n--                         ------      ----\n"
	for status, want := range map[string]bool{
		"Status: inactive\n": false,
		active + "22/tcp                     ALLOW       Anywhere\n":                            true,
		active + "80/tcp                     ALLOW       Anywhere\n":                            false,
		active + "80                         ALLOW       192.168.1.0/24\n":                      false,
		active + "80,443/tcp                 ALLOW       Anywhere\n":                            false,
		active + "Anywhere                   ALLOW       192.168.1.0/24\n":                      false,
		active + "80/tcp                     DENY        Anywhere\n":                            true,
		active + "8080/tcp                   ALLOW       Anywhere\n80/udp   ALLOW   Anywhere\n": true,
	} {
		if got := ufwBlocks(status, "80/tcp"); got != want {
			t.Errorf("%v for:\n%s", got, status)
		}
	}
}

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
