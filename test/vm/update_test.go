package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	owner, phrase = "Ana", "seven quiet windows at night"
	version       = "curl -sS --max-time 10 http://127.0.0.1/api/v1/health | grep -o 'v[0-9][^\"]*'"
)

// withOwner installs acasa and returns its version. Newer ones wait in /root.
func withOwner(t *testing.T, system string) (m *machine, installed string) {
	t.Helper()
	m = withRelease(t, system)
	for _, newer := range []string{"v99.0.0", "v99.1.0"} {
		m.put("../../dist/acasa-"+newer+"-linux-amd64.tar.gz", "/root/"+newer+".tar.gz")
	}
	m.owns(m.run(install))
	return m, m.run(version)
}

func (m *machine) owns(output string) {
	m.t.Helper()
	if got := m.send("setup", "code", codeIn(m.t, output), "name", owner, "password", phrase); got != "200" {
		m.t.Fatalf("setup answers %s", got)
	}
}

// change makes another archive from v99.0.0. The script runs in its folder, and
// each program can be a script, too.
func (m *machine) change(name, script string) (archive string) {
	m.t.Helper()
	m.run("mkdir -p /root/" + name + " && cd /root/" + name + " && tar xzf /root/v99.0.0.tar.gz && cd acasa\n" + script +
		"\ncd .. && tar czf ../" + name + ".tar.gz acasa")
	return "/root/" + name + ".tar.gz"
}

// is checks that one version runs, whole and open to everybody.
func (m *machine) is(want string) {
	m.t.Helper()
	for range 60 { // after a start of the server
		if _, err := m.try(version); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	m.want(version, want)
	m.signsIn(owner, phrase)
	m.want("ls "+home+"/releases | grep -v '^new.partial$'", "current\n"+want) // the next update deletes that one
	m.want("readlink "+home+"/releases/current", want)
	m.want("ls -A "+home+"/updater /run/systemd/system/acasad.socket.d 2>/dev/null | grep -v '^/\\|^$\\|^result.json$' || true", "acasa-updater")
	m.want("journalctl --boot _PID=1 --grep 'ordering cycle' --quiet || true", "")
	m.want("ls -A "+home+"/core "+home+"/hostd/state /etc/systemd/system | grep -E 'reserve|new|before|old$' || true", "")
	m.want("grep -o '\"version\":\"[^\"]*\"' "+home+"/installation.json", `"version":"`+want+`"`)
	m.want("systemctl is-active acasad.socket acasad.service acasa-hostd.service", "active\nactive\nactive")
	m.want("stat -c '%U %a' "+home+"/core/acasa.db "+home+"/hostd/state "+home+"/hostd/state/admin-credentials.json", "acasa 600\nroot 700\nroot 600")
	m.want("for u in "+home+"/releases/current/units/*; do cmp $u /etc/systemd/system/$(basename $u); done", "")
	m.want("cmp "+home+"/releases/current/bin/acasa-updater "+home+"/updater/acasa-updater", "")
}

func program(script string) string {
	return "cat > bin/%s <<'EOF'\n#!/bin/bash\n" + script + "\nEOF\n"
}

func TestUpdate(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m, old := withOwner(t, system)
		const override = unitsDir + "acasad.socket.d/override.conf" // as "systemctl edit" does
		m.run("mkdir -p $(dirname " + override + ") && printf '[Socket]\\nBacklog=64\\n' > " + override + " && systemctl daemon-reload")
		keepsOverride := func() {
			m.want("cat "+override, "[Socket]\nBacklog=64")
			m.want("systemctl show --property=Backlog acasad.socket", "Backlog=64")
		}

		// Nothing changes while something is wrong.
		for archive, says := range map[string]string{
			"/root/acasa.tar.gz": "installed already",
			"/root/none.tar.gz":  "no such file",
			m.change("link", "ln -sf /etc/passwd units/acasad.socket"): "doesn't belong",
			m.change("half", "rm bin/acasa-hostd"):                     "whole release",
			m.change("path", "echo v99.0.0/../x > version"):            "not a version",
			m.change("more", "echo x > bin/sshd"):                      "doesn't belong",
			m.change("unmarked", "sed -i 1d units/acasad.service"):     "doesn't begin with",
		} {
			if out, err := m.try("acasa update " + archive); err == nil || !strings.Contains(out, says) {
				t.Errorf("%s: %v", archive, err)
			}
		}
		if out, err := m.try("sudo -u tester acasa update /root/v99.0.0.tar.gz"); err == nil || !strings.Contains(out, "sudo") {
			t.Errorf("without root: %v", err)
		}
		if out, err := m.try("flock /run/acasa-install.lock acasa update /root/v99.0.0.tar.gz"); err == nil || !strings.Contains(out, "another command") {
			t.Errorf("two commands at once: %v", err)
		}
		m.is(old)

		wentBack := 0
		for _, broken := range []struct{ name, script string }{
			{"hostd-exits", fmt.Sprintf(program("exit 1"), "acasa-hostd")},
			{"hostd-hangs", fmt.Sprintf(program("exec sleep 1000"), "acasa-hostd")},
			{"hostd-stops", "sed -i 's/^Type=notify/&\\nRuntimeMaxSec=3/' units/acasa-hostd.service"},
			{"other-version", "echo v99.0.1 > version"},
			{"migration", fmt.Sprintf(program(`python3 - <<'PY'
import sqlite3
db = sqlite3.connect("/var/lib/acasa/core/acasa.db")
db.execute("DROP TABLE IF EXISTS accounts")
db.execute("PRAGMA user_version = 99")
db.commit()
PY
exit 1`), "acasad")},
			{"deletes", fmt.Sprintf(program("find /var/lib/acasa/core -mindepth 1 -delete; exit 1"), "acasad")},
			{"folder", fmt.Sprintf(program("cd /var/lib/acasa/core; rm acasa.db*; mkdir -p acasa.db/x acasa.db-wal; exit 1"), "acasad")},
			// Root may use the last blocks of ext4, so nothing at all is left.
			{"full-disk", fmt.Sprintf(program(`cd /var/lib/acasa/hostd/state; n=0
for size in 4096M 512M 64M 8M 1M 4K; do while fallocate -l $size fill$((n++)); do :; done; done
echo x > fill && echo it still has space >&2
exit 1`), "acasa-hostd")},
		} {
			archive := m.change(broken.name, broken.script)
			out, err := m.try("acasa update " + archive)
			if err == nil || !strings.Contains(out, "is back with all its data") {
				t.Errorf("%s: %v", broken.name, err)
			}
			wentBack++
			t.Logf("%s: %s", broken.name, out)
			m.is(old)
		}
		m.want("journalctl --boot --unit acasa-hostd --grep '^it still has space' --quiet || true", "")
		m.restart()
		m.is(old)
		keepsOverride()
		inLog := func(result string) string {
			return "grep '\"update-acasa\"' " + home + "/hostd/audit.jsonl | grep -c '\"result\":\"" + result + "\"' || true"
		}
		m.want(inLog("failed"), fmt.Sprint(wentBack))

		// A good one, with one more program and unit.
		archive := m.change("good", `cp bin/acasa bin/acasa-extra
printf '# Managed by acasa.\n[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/var/lib/acasa/releases/current/bin/acasa-extra version\n[Install]\nWantedBy=multi-user.target\n' > units/acasa-extra.service
printf '# Managed by acasa.\n[Service]\nExecStart=/usr/bin/sleep infinity\n' > units/acasa-each@.service
printf '# Managed by acasa.\n[Slice]\nMemoryLow=1M\n' > units/acasa-apps.slice
printf '# Managed by acasa.\n[Service]\nType=oneshot\nExecStart=/usr/bin/true\n' > units/acasa-job.service
printf '# Managed by acasa.\n[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n' > units/acasa-job.timer`)
		// It brings a unit whose name somebody else uses already.
		for _, folder := range []string{unitsDir, "/usr/lib/systemd/system/"} {
			path := folder + "acasa-extra.service"
			m.run("printf '[Service]\\nExecStart=/usr/bin/sleep infinity\\n' > " + path + " && systemctl daemon-reload && systemctl start acasa-extra")
			if out, err := m.try("acasa update " + archive); err == nil || !strings.Contains(out, path+" belongs to another service") {
				t.Errorf("a foreign unit: %v", err)
			}
			m.is(old)
			m.want("cat "+path+"; systemctl is-active acasa-extra", "[Service]\nExecStart=/usr/bin/sleep infinity\nactive")
			m.run("systemctl stop acasa-extra && rm " + path + " && systemctl daemon-reload")
		}
		start := time.Now()
		m.run("acasa update " + archive)
		t.Logf("a good update takes %v", time.Since(start).Round(time.Second))
		m.is("v99.0.0")
		m.want("systemctl is-active acasa-extra.service; systemctl is-enabled acasa-extra.service", "active\nenabled")
		m.want("systemctl is-active acasa-job.timer; systemctl is-active acasa-job.service || true", "active\ninactive")
		m.run("systemd-run --quiet --unit=an-app --slice=acasa-apps.slice sleep infinity")
		m.run("/root/good/acasa/bin/acasa install") // the same version again
		m.run("systemctl start acasa-each@ana.service")
		m.want("systemctl is-active an-app", "active")
		m.run("acasa update /root/v99.1.0.tar.gz")
		m.is("v99.1.0")
		m.want("systemctl is-active an-app", "active")
		m.want("systemctl list-units --all --no-legend 'acasa-extra*' 'acasa-each*' 'acasa-job*'; ls /etc/systemd/system/acasa-e* /etc/systemd/system/*/acasa-[ej]* 2>/dev/null || true", "")
		m.restart()
		m.is("v99.1.0")
		keepsOverride()
		m.want(inLog("failed"), fmt.Sprint(wentBack))
		m.want(inLog("done"), "2")
		m.want("systemctl --failed --no-legend", "")

		m.run("acasa uninstall")
		m.want("ls -d "+home+"/updater /etc/systemd/system/acasa* 2>/dev/null || true", unitsDir+"acasad.socket.d")
	})
}

// TestUpdatePowerCuts pulls the plug at many moments of a good and of a broken
// update. Only the last ones of a good update come after it has proved itself.
func TestUpdatePowerCuts(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m, old := withOwner(t, system)
		broken := m.change("broken", fmt.Sprintf(program("sleep 1; find /var/lib/acasa/core -name 'acasa.db*' -delete; exit 1"), "acasad"))
		m.run("sync")
		for _, archive := range []string{broken, "/root/v99.0.0.tar.gz"} {
			for _, after := range []time.Duration{200, 600, 1000, 1500, 2000, 2500, 3500, 5000, 7000, 9000, 12000, 20000} {
				after *= time.Millisecond
				m.run("systemd-run --quiet --collect --unit=cut /usr/local/bin/acasa update " + archive)
				time.Sleep(after)
				m.powerCut()
				m.run("systemctl is-system-running --wait >/dev/null || true")
				now := m.run("readlink " + home + "/releases/current")
				t.Logf("%s, cut after %v: %s", archive, after, now)
				if now != old && (archive == broken || now != "v99.0.0") {
					t.Fatalf("%s runs", now)
				}
				m.is(now)
				if now != old {
					return
				}
			}
		}
		t.Error("the good update never came to its end")
	})
}

// TestTheUpdaterDies kills it until systemd gives up. Whoever can reach acasa
// then must see a whole version, and a restart of the server repairs the rest.
func TestTheUpdaterDies(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m, old := withOwner(t, system)
		m.run("acasa install --port 8080") // the private port must win over this one, too
		m.run(`systemd-run --quiet --collect --unit=update /usr/local/bin/acasa update /root/v99.0.0.tar.gz
for i in $(seq 300); do grep -q '"switch"' ` + home + `/updater/journal.json 2>/dev/null && break; sleep 0.05; done
for i in $(seq 150); do systemctl kill --signal=KILL acasa-update.service 2>/dev/null || true; sleep 0.05; done`)
		_, reached := m.try("curl -sS --max-time 5 http://127.0.0.1:8080/api/v1/health")
		_, open := m.try("test -e " + home + "/updater/journal.json")
		if open != nil {
			t.Error("the updater wasn't stopped in the middle")
		}
		if reached == nil {
			t.Error("somebody can visit while the update is open")
		}
		if out, err := m.try("acasa update /root/v99.0.0.tar.gz"); err == nil || !strings.Contains(out, "Restart") {
			t.Errorf("another update: %v", err)
		}
		m.restart()
		m.want(strings.Replace(version, "127.0.0.1", "127.0.0.1:8080", 1), old)
		m.run("acasa install --port 80")
		m.is(old)
		// The command was killed before the updater ran.
		m.run(`echo '{"id":"x","from":"` + old + `","to":"v99.0.0","step":"asked"}' > ` + home + `/updater/journal.json`)
		m.run("acasa update /root/v99.0.0.tar.gz")
		m.is("v99.0.0")
	})
}
