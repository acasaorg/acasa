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
		m.put("../../.dev/releases/acasa-"+newer+"-linux-amd64.tar.gz", "/root/"+newer+".tar.gz")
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

// answers waits after a start of the server.
func (m *machine) answers(want string) {
	m.t.Helper()
	for range 60 {
		if _, err := m.try(version); err == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	m.want(version, want)
	m.signsIn(owner, phrase)
}

// is checks that one version runs, whole and open to everybody.
func (m *machine) is(want string) {
	m.t.Helper()
	m.whole(want)
	m.want("ls "+home+"/releases", "current\n"+want)
	m.want("ls -A "+home+"/updater | grep -v '^result.json$'", "acasa-updater")
}

// afterCut is the same after a power cut at any moment. Before an update is open,
// the archive can be unpacked in part or as a whole, and the journal half written.
// The next update deletes both.
func (m *machine) afterCut(want string) {
	m.t.Helper()
	if m.run("ls -A "+home+"/releases "+home+"/updater | grep -E '[.]partial$|^[.]acasa-new-' || true") == "" {
		m.is(want)
		return
	}
	m.t.Log("cut before the update was open")
	m.whole(want)
	m.want("ls "+home+"/releases | grep -v '[.]partial$'", "current\n"+want)
	m.want("ls -A "+home+"/updater | grep -v '^[.]acasa-new-\\|^result.json$'", "acasa-updater")
}

func (m *machine) whole(want string) {
	m.t.Helper()
	m.answers(want)
	m.want("readlink "+home+"/releases/current", want)
	m.want("ls -A /run/systemd/system/acasad.socket.d 2>/dev/null || true", "")
	m.want("journalctl --boot _PID=1 --grep 'ordering cycle' --quiet 2>/dev/null || true", "")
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
			// It still answers, but doesn't know the admins any more.
			{"admins-damaged", "mv bin/acasa-hostd bin/acasa-real\n" + fmt.Sprintf(program(`rm /var/lib/acasa/hostd/state/admin-credentials.json
exec /var/lib/acasa/releases/current/bin/acasa-real "$@"`), "acasa-hostd")},
			{"admins-forgotten", "mv bin/acasa-hostd bin/acasa-real\n" + fmt.Sprintf(program(`cd /var/lib/acasa/hostd; rm state/admin-credentials.json
echo '{"format":1,"code_sha256":"`+strings.Repeat("0", 64)+`"}' > setup.json
exec /var/lib/acasa/releases/current/bin/acasa-real "$@"`), "acasa-hostd")},
			// These two would only show at the next start of the server.
			{"updater-exits", "cp /usr/bin/false bin/acasa-updater"},
			{"recover-fails", "sed -i 's/^UMask=/User=nobody-knows\\n&/' units/acasa-recover.service"},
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
		m.want("journalctl --boot --unit acasa-hostd --grep '^it still has space' --quiet 2>/dev/null || true", "")
		m.restart()
		m.is(old)
		keepsOverride()
		inLog := func(result string) string {
			return "grep '\"update-acasa\"' " + home + "/hostd/audit.jsonl | grep -c '\"result\":\"" + result + "\"' || true"
		}
		m.want(inLog("failed"), fmt.Sprint(wentBack))

		// What a power cut can leave before an update is open, also of another version.
		m.run("cd " + home + " && cp -r releases/" + old + " releases/v0.0.2 && mkdir releases/new.partial releases/v0.0.3.partial && echo half > updater/.acasa-new-1")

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

		// Without an open update, nothing needs the updater.
		m.run("cp /usr/bin/false " + home + "/updater/acasa-updater")
		m.restart()
		m.answers("v99.1.0")
		m.run("acasa install") // repairs it
		m.is("v99.1.0")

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
				m.afterCut(now)
				if now != old {
					return
				}
			}
		}
		t.Error("the good update never came to its end")
	})
}

// TestADroppedUnit cuts the power while a version runs that no longer has one of
// the units. It must run again right after the start, and not only after another.
func TestADroppedUnit(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m, _ := withOwner(t, system)
		m.run("acasa update " + m.change("with-timer", `printf '# Managed by acasa.\n[Service]\nType=oneshot\nExecStart=/usr/bin/true\n' > units/acasa-job.service
printf '# Managed by acasa.\n[Unit]\nRequires=acasa-recover.service\nAfter=acasa-recover.service\n[Timer]\nOnCalendar=daily\n[Install]\nWantedBy=timers.target\n' > units/acasa-job.timer`))
		m.is("v99.0.0")
		without := m.change("without-timer", "cd .. && tar xzf /root/v99.1.0.tar.gz && cd acasa\n"+fmt.Sprintf(program("exec sleep 1000"), "acasa-hostd"))
		m.run("systemd-run --quiet --collect --unit=cut /usr/local/bin/acasa update " + without + `
for i in $(seq 300); do test -e /etc/systemd/system/acasa-job.timer || break; sleep 0.1; done
! test -e /etc/systemd/system/acasa-job.timer; sleep 3`)
		m.powerCut()
		m.run("systemctl is-system-running --wait >/dev/null || true")
		m.is("v99.0.0")
		m.want("systemctl is-active acasa-job.timer", "active")
	})
}

// TestFullDisk starts the server with an open update and without any space. The
// files of one version are whole in each of these steps, so nothing may keep it
// off. acasad can't open its database without any space, also without an update.
// But it must try again, and answer as soon as there is some.
func TestFullDisk(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m, old := withOwner(t, system)
		const other = "v0.0.1"
		for _, c := range []struct{ step, from, to string }{
			{"asked", old, other}, {"copy", old, other}, {"undone", old, other}, {"keep", other, old},
		} {
			m.run(`cd ` + home + ` && mkdir releases/` + other + ` updater/state && echo half > updater/acasa.db
echo '{"id":"` + c.step + `","from":"` + c.from + `","to":"` + c.to + `","step":"` + c.step + `"}' > updater/journal.json
for folder in updater /etc/systemd/system; do head -c 4M /dev/urandom > $folder/.acasa-reserve; done
mkdir /root/fill && sync; n=0
for size in 4096M 512M 64M 8M 1M 4K; do while fallocate -l $size /root/fill/$((n++)) 2>/dev/null; do :; done; done
if echo x > /root/fill/x; then exit 1; fi 2>/dev/null`)
			m.restart()
			m.want("systemctl is-active acasa-recover.service acasad.socket acasa-hostd.service", "active\nactive\nactive")
			m.run("rm -r /root/fill")
			m.answers(old)
			m.restart() // whatever didn't fit is done now
			m.is(old)
			if t.Failed() {
				t.Fatalf("in %s", c.step)
			}
		}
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
