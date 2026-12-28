package vm

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

const (
	home    = "/var/lib/acasa"
	install = "/root/acasa/bin/acasa install"
	health  = "curl -sS --max-time 10 -o /dev/null -w '%{http_code}' http://127.0.0.1"
)

// withRelease starts a system and unpacks what "make release" built.
func withRelease(t *testing.T, system string, disks ...int64) *machine {
	t.Helper()
	m := boot(t, system, disks...)
	m.put("../../dist/acasa-linux-amd64.tar.gz", "/root/acasa.tar.gz")
	m.run("tar -C /root -xzf /root/acasa.tar.gz")
	return m
}

var codePattern = regexp.MustCompile(`(?m)^  ([A-Z0-9]{4}-[A-Z0-9]{4}-[A-Z0-9]{4})$`)

func codeIn(t *testing.T, output string) string {
	t.Helper()
	found := codePattern.FindStringSubmatch(output)
	if found == nil {
		t.Fatalf("no setup code in:\n%s", output)
	}
	return found[1]
}

// send posts JSON to the API and returns the status.
func (m *machine) send(path string, pairs ...string) string {
	m.t.Helper()
	var fields []string
	for i := 0; i < len(pairs); i += 2 {
		fields = append(fields, fmt.Sprintf("%q: %q", pairs[i], pairs[i+1]))
	}
	return m.run(health + "/api/v1/" + path + " -H 'Content-Type: application/json' --data " + quote("{"+strings.Join(fields, ", ")+"}"))
}

func TestInstall(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		const name, phrase = "Ana", "seven quiet windows at night"

		// Nothing changes while something is wrong.
		m.run("python3 -m http.server 80 >/dev/null 2>&1 & echo $! > /root/other; timeout 30 sh -c 'until curl -so /dev/null http://127.0.0.1; do sleep 0.2; done'")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "port 80") {
			t.Errorf("a taken port: %v", err)
		}
		m.run("kill $(cat /root/other)")
		m.run("useradd --create-home acasa")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "called acasa") {
			t.Errorf("somebody is called acasa: %v", err)
		}
		m.run("userdel --remove acasa 2>/dev/null")
		m.run("groupadd acasa && gpasswd --add tester acasa")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "out of it: tester") {
			t.Errorf("a group is called acasa: %v", err)
		}
		m.run("groupdel acasa && touch /usr/local/bin/acasa")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "another program") {
			t.Errorf("another program is called acasa: %v", err)
		}
		m.run("rm /usr/local/bin/acasa")
		m.run("printf '[Unit]\\nDescription=foreign\\n' > /etc/systemd/system/acasad.service")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "another service") {
			t.Errorf("a foreign unit: %v\n%s", err, out)
		}
		m.want("cat /etc/systemd/system/acasad.service", "[Unit]\nDescription=foreign")
		m.run("rm /etc/systemd/system/acasad.service")
		if out, err := m.try("/root/acasa/bin/acasa uninstall"); err == nil || !strings.Contains(out, "isn't installed") {
			t.Errorf("uninstall without acasa: %v", err)
		}
		if out, err := m.try("sudo -u tester /bin/true; cp -r /root/acasa /tmp/ && sudo -u tester /tmp/acasa/bin/acasa install"); err == nil || !strings.Contains(out, "sudo") {
			t.Errorf("without root: %v", err)
		}
		m.want("ls -d /var/lib/acasa /etc/acasa /etc/systemd/system/acasa* /etc/sysusers.d/acasa.conf 2>/dev/null || true", "")

		first := codeIn(t, m.run("umask 077; "+install)) // as on a hardened server
		out := m.run(install)                            // again
		code := codeIn(t, out)
		if code == first || !strings.Contains(out, "http://10.0.2.15\n") {
			t.Errorf("the second run printed:\n%s", out)
		}
		m.want(health+"/", "200")
		if got := m.send("setup", "code", first, "name", name, "password", phrase); got == "200" {
			t.Error("the code of the first run still works")
		}
		if got := m.send("setup", "code", code, "name", name, "password", phrase); got != "200" {
			t.Errorf("setup answers %s", got)
		}
		m.rights()

		m.restart()
		m.signsIn(name, phrase)
		m.want("journalctl --boot _PID=1 --grep 'ordering cycle' --quiet || true", "")
		if out := m.run("acasa install"); codePattern.MatchString(out) {
			t.Error("a server with an owner gets a setup code")
		}
		m.signsIn(name, phrase)
		m.run("acasa install --port 8080")
		m.want(health+":8080/", "200")
		m.run("acasa install") // keeps the port
		m.want(health+":8080/", "200")

		m.run("mkdir -p /etc/systemd/system/acasad.socket.d && printf '[Socket]\\nBacklog=256\\n' > /etc/systemd/system/acasad.socket.d/override.conf")
		m.run("acasa uninstall")
		m.want("ls /usr/local/bin/acasa "+home+"/releases /etc/systemd/system/acasa*.service /etc/systemd/system/acasad.socket /etc/systemd/system/acasad.socket.d/port.conf 2>/dev/null || true", "")
		m.want("cat /etc/systemd/system/acasad.socket.d/override.conf", "[Socket]\nBacklog=256")
		m.run("rm /etc/systemd/system/acasad.socket.d/override.conf && rmdir /etc/systemd/system/acasad.socket.d")
		m.want("systemctl list-units --all --no-legend 'acasa*'", "")
		m.run(install)
		m.signsIn(name, phrase)
		m.want("systemctl --failed --no-legend", "")
	})
}

func (m *machine) signsIn(name, phrase string) {
	m.t.Helper()
	if got := m.send("session", "name", name, "password", phrase); got != "200" {
		m.t.Errorf("signing in answers %s", got)
	}
}

// rights checks what each part may do, as the design note says.
func (m *machine) rights() {
	m.t.Helper()
	m.want("cd "+home+" && stat -c '%n %U:%G %a' . releases core hostd installation.json /etc/acasa /run/acasa/hostd.sock",
		`. root:root 755
releases root:root 755
core acasa:acasa 700
hostd root:root 700
installation.json root:root 644
/etc/acasa root:root 755
/run/acasa/hostd.sock root:acasa 660`)
	m.want("ps -o user= -C acasad; ps -o user= -C acasa-hostd", "acasa\nroot")
	m.want("systemctl is-enabled acasad.socket acasad.service acasa-hostd.service", "enabled\nenabled\nenabled")
	// The same limits as the service, for somebody who has taken it over. Without
	// --pipe, because SELinux doesn't let systemd have the pipe of this connection.
	limits := "$(systemctl cat acasad.service | grep -E '^(Protect|Private|Restrict|Read|Capability|NoNew|Memory|SystemCall|Lock)' | sed 's/^/-p /')"
	for _, path := range []string{home, home + "/releases/current/bin", home + "/hostd", "/etc", "/usr/local/bin", "/root", "/home"} {
		if _, err := m.try("IFS=$'\\n'; systemd-run --quiet --wait -p User=acasa " + strings.ReplaceAll(limits, "-p ", "--property=") + " touch " + path + "/x"); err == nil {
			m.t.Errorf("acasad could write to %s", path)
		}
	}
	m.run("IFS=$'\\n'; systemd-run --quiet --wait -p User=acasa " + strings.ReplaceAll(limits, "-p ", "--property=") + " touch " + home + "/core/x")
	m.run("rm " + home + "/core/x")
}

// TestPowerCuts pulls the plug at many moments, and runs the command again.
func TestPowerCuts(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		m.run("sync")
		cut := func(command string, after time.Duration) {
			m.run("systemd-run --quiet --collect --unit=cut " + command)
			time.Sleep(after)
			m.powerCut()
		}
		const name, phrase = "Ana", "seven quiet windows at night"
		owned := false
		for _, after := range []time.Duration{50, 150, 300, 600, 1200, 2500} {
			after *= time.Millisecond
			cut(install, after)
			out := m.run(install)
			m.want(health+"/", "200")
			if !owned {
				if got := m.send("setup", "code", codeIn(t, out), "name", name, "password", phrase); got != "200" {
					t.Fatalf("after %v, setup answers %s", after, got)
				}
				owned = true
			}
			m.powerCut() // right after "acasa is running"
			m.run("systemctl is-system-running --wait >/dev/null || true")
			m.signsIn(name, phrase)

			cut("/usr/local/bin/acasa uninstall", after)
			if _, err := m.try("command -v acasa"); err == nil {
				m.run("acasa uninstall")
			}
			m.want("ls "+home+"/releases /etc/systemd/system/acasa* 2>/dev/null || true", "")
		}
		m.run(install)
		m.signsIn(name, phrase)

		// The power went away while a release was put in place, or taken away.
		m.run("rm -r " + home + "/releases/v*")
		m.run("/root/acasa/bin/acasa uninstall")
		m.want("ls "+home+"/releases /usr/local/bin/acasa 2>/dev/null || true", "")
	})
}

func TestVersions(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		state := func(version string, finished bool) {
			m.run(fmt.Sprintf(`mkdir -p %s && echo '{"version":%q,"finished":%v}' > %s/installation.json`, home, version, finished, home))
		}
		state("v99.0.0", true)
		if out, err := m.try(install); err == nil || !strings.Contains(out, "installed already") {
			t.Errorf("another version: %v", err)
		}
		state("v99.0.0", false)
		if out, err := m.try(install); err == nil || !strings.Contains(out, "can't read") {
			t.Errorf("data of a newer version: %v", err)
		}
		state("v0.0.0-20200101000000-000000000000", false) // an older one never finished
		m.run("mkdir -p " + home + "/updater && touch " + home + "/updater/journal.json")
		if out, err := m.try(install); err == nil || !strings.Contains(out, "update") {
			t.Errorf("an open update: %v", err)
		}
		m.run("rm " + home + "/updater/journal.json")
		m.run(install)
		m.want(health+"/", "200")

		// The same version repairs what was damaged.
		m.run("rm " + home + "/releases/current/bin/acasad && echo x > " + home + "/installation.json")
		m.run(install)
		m.want(health+"/", "200")
		m.want("grep -o true "+home+"/installation.json", "true")
	})
}
