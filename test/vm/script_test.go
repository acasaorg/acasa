package vm

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fetchScript = "curl -fsSL http://127.0.0.1:9000/install.sh"

// asTester runs a script as somebody with sudo, like a person at the terminal.
// Everything else here is root already.
func asTester(script string) string {
	return "sudo -u tester -i sh -c " + quote(script)
}

// TestScript installs with one line, as a person does. It is also for systems
// that acasa isn't tested on: make vm-test T=TestScript VM='$(OTHERS)'.
func TestScript(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := boot(t, system)
		archive := "/" + oldOne + "/acasa-" + oldOne + "-linux-amd64.tar.gz"
		m.run("mkdir -p " + site + "/" + oldOne)
		m.put("../../.dev/releases/testsite", "/root/testsite")
		m.put("../../.dev/releases/site/install.sh", site+"/install.sh")
		m.put("../../.dev/releases/site"+archive, site+archive)
		m.run("chmod +x /root/testsite")
		m.serve()
		nothing := func(after string) {
			t.Helper()
			if got := m.run("ls -d " + home + " /etc/systemd/system/acasa* /var/tmp/acasa.* 2>/dev/null || true"); got != "" {
				t.Errorf("%s left behind:\n%s", after, got)
			}
		}

		// Half a script does nothing, wherever it stops.
		script, err := os.ReadFile("../../.dev/releases/site/install.sh")
		must(t, err)
		last := strings.LastIndex(string(script), `{ main "$@"; }`)
		for _, end := range []int{last / 2, last, last + 1, last + 6, last + 11, last + 13} {
			half := filepath.Join(t.TempDir(), "half")
			must(t, os.WriteFile(half, script[:end], 0o600))
			m.put(half, "/root/half.sh")
			if out, _ := m.try("sh < /root/half.sh"); strings.Contains(out, "Downloading") {
				t.Errorf("the first %d bytes of the script do something:\n%s", end, out)
			}
		}
		nothing("half a script")

		m.run("cp " + site + archive + " /root/right; printf x >> " + site + archive)
		if out, err := m.try(asTester(fetchScript + " | sh")); err == nil || !strings.Contains(out, "damaged") {
			t.Errorf("a changed archive: %v\n%s", err, out)
		}
		m.run("mv " + site + archive + " /root/wrong")
		if out, err := m.try(asTester(fetchScript + " | sh")); err == nil || !strings.Contains(out, "download failed") {
			t.Errorf("no archive: %v\n%s", err, out)
		}
		nothing("a failed download")
		m.run("mv /root/right " + site + archive)

		out := m.run("time -p " + asTester(fetchScript+" | sh -s -- --port 8080"))
		t.Log(out)
		if tested := system == "debian-13" || system == "ubuntu-26.04"; strings.Contains(out, "isn't tested on") == tested {
			t.Errorf("it says the wrong thing about this system:\n%s", out)
		}
		m.want("ls -d /var/tmp/acasa.* 2>/dev/null || true", "")
		m.want(health+":8080/", "200")
		m.run(fetchScript + " | sh -s -- --port 80") // again, now as root, and the port moves
		m.want(health+"/", "200")
		if out := m.run(fetchScript + " | sh"); strings.Contains(out, "firewall") {
			t.Errorf("advice about a firewall that is off:\n%s", out)
		}
		if strings.HasPrefix(system, "ubuntu") { // the only ones here that bring a firewall
			m.run("ufw allow 22/tcp && ufw --force enable")
			if out := m.run(fetchScript + " | sh"); !strings.Contains(out, "sudo ufw allow 80/tcp") {
				t.Errorf("no advice about the firewall:\n%s", out)
			}
			m.run("ufw allow 80/tcp")
			if out := m.run(fetchScript + " | sh"); strings.Contains(out, "firewall") {
				t.Errorf("advice about an open port:\n%s", out)
			}
		}
		m.owns(m.run(fetchScript + " | sh"))
		m.rights()

		m.restart()
		m.signsIn(owner, phrase)
		m.want("systemctl list-units --failed --no-legend 'acasa*'", "")
		if out, err := m.try("/usr/local/bin/acasa doctor"); err != nil {
			t.Errorf("doctor: %v\n%s", err, out)
		}
		// Some systems give all files their labels again after an upgrade.
		if m.run("cat /sys/fs/selinux/enforce 2>/dev/null || true") == "1" {
			m.run("restorecon -RF " + home)
			m.restart()
			m.signsIn(owner, phrase)
		}
		m.run("/usr/local/bin/acasa uninstall")
		m.want("semodule --list-modules 2>/dev/null | grep acasa || true", "")
		m.serve()                    // it ended with the restart
		m.run(fetchScript + " | sh") // goes on with the data that was kept
		m.signsIn(owner, phrase)
	})
}
