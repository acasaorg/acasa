package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestRestore loses the whole server, and gets it back with nothing but the
// backup disk and the recovery key. Then it takes the wrong backup, a broken
// acasad and power cuts.
func TestRestore(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system, 2<<30)
		m.owns(m.run(install))
		const ana, ion = "ana", "ion" // files with cookies
		signIn := func(who, name, phrase, want string) {
			t.Helper()
			if code, text := m.api(who, "POST", "session", "name", name, "password", phrase); code != want {
				t.Errorf("%s signs in: %s %s, want %s", name, code, text, want)
			}
		}
		addIon := func() {
			t.Helper()
			signIn(ana, owner, phrase, "200")
			if code, text := m.api(ana, "POST", "accounts", "name", "Ion", "password", phrase); code != "201" {
				t.Fatalf("a member: %s %s", code, text)
			}
		}
		const people = `curl -sS --fail-with-body --cookie /root/ana http://127.0.0.1/api/v1/accounts | grep -o '"id":"[^"]*"' | sort`
		addIon()
		before := m.run(people)
		m.run("mkfs.ext4 -q /dev/disk/by-id/virtio-extra0; " + plugIn + "; cat > /root/answers.py <<'E'\n" + answers + "E")
		m.run("python3 /root/answers.py '" + backups + "/acasa'; acasa backup key | head -1 > /root/key")
		version := m.run("readlink " + home + "/releases/current")

		// The disk of the server is lost.
		m.run("acasa uninstall; rm -rf " + home + " /etc/acasa; userdel acasa; rm -f /root/ana")
		m.run(install)
		if out, err := m.try("acasa restore </dev/null"); err == nil || !strings.Contains(out, "--folder") {
			t.Errorf("a new server without a folder: %v %s", err, out)
		}
		if out, err := m.try("(cat /root/key; echo; echo no) | acasa restore --folder '" + backups + "/acasa'"); err == nil || !strings.Contains(out, "nothing has changed") {
			t.Errorf("without a yes: %v %s", err, out)
		}
		restore := "(cat /root/key; echo; echo yes) | acasa restore --folder '" + backups + "/acasa'"
		said := m.run(restore)
		t.Log(said)
		if !strings.Contains(said, `names with a new password, and you have that account again: "`+owner+`"`) {
			t.Error("it doesn't name the admin")
		}
		m.want("curl -sS http://127.0.0.1/api/v1/setup | grep -o waiting", "waiting")
		signIn(ion, "Ion", phrase, "200")
		const newPhrase = "another long phrase of the owner"
		if got := m.send("setup", "code", codeIn(t, said), "name", owner, "password", newPhrase); got != "200" {
			t.Fatalf("the owner comes back: %s", got)
		}
		signIn(ana, owner, newPhrase, "200")
		m.want(people, before)
		m.want("grep -c restore-acasa "+home+"/hostd/audit.jsonl", "1")
		clean := func() {
			t.Helper()
			m.want("ls -A "+home+"/updater | grep -v 'result.json$'", "acasa-updater")
			m.want("ls -A "+home+"/core | grep -E 'old|before|prepare' || true", "")
			m.want("ls -A /run/systemd/system/acasad.socket.d 2>/dev/null || true", "")
			m.want("readlink "+home+"/releases/current; ls "+home+"/releases", version+"\ncurrent\n"+version)
			m.want("systemctl is-active acasad.socket acasad.service acasa-hostd.service", "active\nactive\nactive")
			m.want("stat -c '%U %a' "+home+"/core/acasa.db "+home+"/hostd/state "+home+"/backup/before-restore", "acasa 600\nroot 700\nroot 700")
		}
		clean()
		// It makes its own backups there now.
		m.run("systemctl start acasa-backup.service; acasa backup status")

		// A member is gone, and comes back with the newest backup. Undo takes it
		// back, and another undo is the restore again.
		member := m.run(`curl -sS --cookie /root/ion http://127.0.0.1/api/v1/session | grep -o '"id":"[^"]*"' | head -1 | cut -d'"' -f4`)
		if code, text := m.api(ana, "DELETE", "accounts/"+member); code != "204" {
			t.Fatalf("deleting a member: %s %s", code, text)
		}
		for i, c := range []struct{ command, ion string }{
			{"printf '\\nyes\\n' | acasa restore", "200"}, {"echo yes | acasa restore --undo", "403"}, {"echo yes | acasa restore --undo", "200"},
		} {
			said := m.run(c.command)
			if !strings.Contains(said, "Admins keep their passwords of today") {
				t.Errorf("%d: %s", i, said)
			}
			signIn(ana, owner, newPhrase, "200")
			signIn(ion, "Ion", phrase, c.ion)
			clean()
		}

		// The restored data doesn't work: everything from before comes back. The broken
		// program deletes only the restored data, while acasa is open only for the updater.
		good := "/root/acasad"
		program := home + "/releases/" + version + "/bin/acasad"
		m.run("cp -a " + program + " " + good + "; cat > /root/broken <<'E'\n#!/bin/bash\ncase \"$*\" in *-copy*) exec /usr/local/lib/acasad \"$@\";; esac\n" +
			"[ -e /run/systemd/system/acasad.socket.d/zzz-acasa-private.conf ] && find /var/lib/acasa/core -name 'acasa.db*' -delete; exit 1\nE\ninstall -m 755 " + good + " /usr/local/lib/acasad")
		break1 := "install -m 755 /root/broken " + program + ".new; mv " + program + ".new " + program
		repair := "install -m 755 " + good + " " + program + ".new; mv " + program + ".new " + program
		addIonAgain := func() {
			t.Helper()
			signIn(ana, owner, newPhrase, "200")
			signIn(ion, "Ion", phrase, "200")
		}
		// It runs on with the program that is open, until the updater starts the broken one.
		// The repair comes while the old data is back and systemd tries again.
		m.run(break1 + "; (while ! grep -qs '\"step\":\"undo\"' " + home + "/updater/journal.json; do sleep 0.01; done; " + repair + ") >/dev/null 2>&1 &")
		if out, err := m.try("echo yes | acasa restore --undo"); err == nil || !strings.Contains(out, "the data from before is back") {
			t.Errorf("a broken acasad: %v %s", err, out)
		}
		m.run(repair + "; systemctl reset-failed acasad.service; systemctl restart acasad.service")
		m.answersTo(version)
		addIonAgain()
		clean()

		// The plug, at many moments of an undo. Ion is there before it or after it.
		for i := range 10 {
			at := time.Duration(200+700*i) * time.Millisecond
			had := m.hasIon(ion)
			m.run("systemd-run --quiet --collect --unit=cut sh -c 'echo yes | acasa restore --undo'")
			time.Sleep(at)
			m.powerCut()
			m.run("systemctl is-system-running --wait >/dev/null || true")
			m.answersTo(version)
			signIn(ana, owner, newPhrase, "200")
			now := m.hasIon(ion)
			t.Logf("cut after %s: a member before %v, now %v", at, had, now)
			m.want("systemctl is-active acasad.socket acasad.service acasa-hostd.service", "active\nactive\nactive")
			m.want("ls "+home+"/updater/journal.json 2>/dev/null || true", "")
			m.want("test -s "+home+"/backup/before-restore/acasa.db && echo there", "there")
		}
		if out := m.run("echo yes | acasa restore --undo"); !strings.Contains(out, "acasa has the restored data") {
			t.Errorf("after the cuts: %s", out)
		}
		clean()
		m.want("systemctl --failed --no-legend", "")
		m.run(fmt.Sprintf("! journalctl | grep -F \"$(cat /root/key)\"; ! grep -rlF \"$(cat /root/key)\" %s --exclude-dir=backup", home))
	})
}

func (m *machine) hasIon(who string) bool {
	m.t.Helper()
	code, text := m.api(who, "POST", "session", "name", "Ion", "password", phrase)
	if code != "200" && code != "403" {
		m.t.Errorf("signing in answers %s %s", code, text)
	}
	return code == "200"
}

// answersTo waits after a start of the server.
func (m *machine) answersTo(want string) {
	m.t.Helper()
	for range 120 {
		if out, err := m.try(version); err == nil && out == want {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	m.want(version, want)
}
