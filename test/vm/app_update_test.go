package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	kumaID   = "uptime-kuma"
	kumaData = home + "/apps/" + kumaID + "/data"
	kumaOld  = "2.5.12"
	kumaNew  = "2.5.13"
	kumaBad  = "2.5.99" // never passes its check
)

// offers puts another version of Uptime Kuma on the website.
func (m *machine) offers(version string) {
	m.t.Helper()
	m.run("/root/testsite -folder " + site + " -apps -kuma " + version)
	if _, err := m.try("systemctl is-active site"); err != nil { // after a restart of the server
		m.serve()
	}
	m.run("systemctl restart acasad")
	for end := time.Now().Add(2 * time.Minute); ; time.Sleep(time.Second) {
		now := m.storeApp(kumaID)
		if now.Installed == nil && now.CanInstall || now.Update == version {
			return
		}
		if time.Now().After(end) {
			m.t.Fatalf("version %s isn't offered: %+v", version, now)
		}
	}
}

// reaches waits until an update is in this step, and until the script works.
func (m *machine) reaches(step, script string) {
	m.t.Helper()
	m.run(fmt.Sprintf(`for i in $(seq 6000); do
  if grep -q '"step": *"%s"' %s/hostd/app-updates/%s.json 2>/dev/null && { %s; } >/dev/null 2>&1; then exit 0; fi
  sleep 0.02
done; cat %s/hostd/app-updates/%s.json; exit 1`, step, home, kumaID, script, home, kumaID))
}

// runs checks that this version is the app, and that its door is open.
func (m *machine) runs(version string) {
	m.t.Helper()
	var now storeApp
	for end := time.Now().Add(5 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		now = m.storeApp(kumaID)
		if now.State == "running" && now.Job != nil && now.Job.State != "running" {
			break
		}
	}
	if now.State != "running" || now.Installed == nil || now.Installed.Version != version {
		m.t.Fatalf("got %+v, want version %s\n%s", now, version, m.run("journalctl --boot --no-pager --lines 40 --unit 'acasa*'"))
	}
	m.opens("cookies", "200")
	m.opens("ion", "200")
	image := kumaNew
	if version == kumaOld {
		image = kumaOld
	}
	m.want("docker ps --format '{{.Image}}' | grep -o ':2[0-9.]*'", ":"+image)
}

func (m *machine) wentBack(reason string) {
	m.t.Helper()
	m.runs(kumaOld)
	if last := m.storeApp(kumaID).Last; last == nil || last.Worked || last.Reason != reason {
		m.t.Errorf("the last update: %+v, want %q", last, reason)
	}
}

// TestAppUpdate updates an app with the real Docker, and takes the power away in
// each step. See docs/design/2027-01-02-app-updates.md.
func TestAppUpdate(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		const (
			listing = "cd " + kumaData + "/odd && find . -printf '%P %y %U %G %m %s %n %l %T@\\n' | sort && stat -c %b hole && cat ours"
			copies  = "ls -A " + home + "/apps | grep '^[.]acasa' || true"
			part    = "ls -d " + home + "/apps/.acasa-%s-*"
		)
		m := bootWithMemory(t, system, 2048)
		m.put("../../.dev/releases/acasa-"+newOne+"-linux-amd64.tar.gz", "/root/new.tar.gz")
		m.put("../../.dev/releases/testsite", "/root/testsite")
		m.owns(m.run("chmod +x /root/testsite; tar -C /root -xzf /root/new.tar.gz; " + install))
		_, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq docker.io", nil)
		must(t, err)
		m.run("/root/testsite -folder " + site + " -apps -kuma " + kumaOld)
		m.serve()
		m.signIn()
		m.offers(kumaOld)
		m.press(kumaID, "install")
		m.ends(kumaID, "running", "")
		const first, second = "a first one for Ion", "another one that Ion chose"
		_, text := m.api("cookies", "POST", "accounts", "name", "Ion", "password", first)
		ion := strings.Split(strings.SplitAfter(text, `"id":"`)[1], `"`)[0]
		m.api("ion", "POST", "session", "name", "Ion", "password", first)
		m.api("ion", "POST", "password/change", "old_password", first, "new_password", second)
		m.api("cookies", "PUT", "apps/"+kumaID+"/people/"+ion)
		m.runs(kumaOld)

		// Files of all kinds, and enough of them that a copy takes a moment.
		m.run("mkdir " + kumaData + "/odd && cd " + kumaData + `/odd
echo precious > ours; ln ours same; ln -s /etc/shadow shadow; mkfifo pipe; truncate -s 300M hole; echo end >> hole
mkdir -m 1770 closed; echo x > closed/x; chown -R 1234:4321 closed; chmod 600 closed/x; touch -d 2001-02-03 closed/x
head -c 300M /dev/urandom > much; sync`)
		before := m.run(listing)
		same := func() {
			t.Helper()
			m.want(listing, before)
			m.want("ls "+kumaData+"/odd/during 2>/dev/null || true", "")
			m.want("grep -rls '^root:' "+home+"/apps --include=shadow --devices=skip 2>/dev/null || true", "")
		}

		// What can't be copied is refused while the app still runs.
		m.offers(kumaBad)
		m.run("cp /bin/true " + kumaData + "/suid && chmod 4755 " + kumaData + "/suid")
		id := m.run("docker ps --quiet")
		m.press(kumaID, "update")
		m.ends(kumaID, "running", "app_not_copyable")
		m.want("docker ps --quiet", id)
		m.run("rm " + kumaData + "/suid")

		// A version that doesn't work, and an acasad that restarts in the middle.
		m.press(kumaID, "update")
		m.reaches("starting", "true")
		m.run("echo new > " + kumaData + "/odd/during; systemctl restart acasad")
		m.opens("cookies", "503 app_closed")
		m.opens("ion", "503 app_closed")
		m.wentBack("app_unhealthy")
		same()
		m.want("grep '\"update-app\"' "+home+"/hostd/audit.jsonl | grep -c '\"result\":\"started\"'", "1")
		if _, text := m.api("cookies", "GET", "alerts"); !strings.Contains(text, `"app_update_failed"`) {
			t.Errorf("no alert: %s", text)
		}

		// The disk fills up while the folder is copied. Debian keeps 5% of it for root, and
		// df doesn't count them, so acasa-hostd would still have space.
		m.run("tune2fs -m 0 $(findmnt --noheadings --output SOURCE --target " + home + ")")
		m.press(kumaID, "update")
		m.reaches("stopping", "fallocate -l $(($(df --output=avail -B1M "+home+" | tail -1) - 200))M "+home+"/fill") // at once, before the copy is complete
		m.wentBack("no_space")
		m.run("rm " + home + "/fill")
		same()

		// The power goes in every step: before, during and after each copy.
		for _, cut := range []struct{ version, step, when string }{
			{kumaNew, "stopping", "true"},
			{kumaNew, "stopping", fmt.Sprintf(part, "back") + ".part"},
			{kumaNew, "starting", "true"},
			{kumaNew, "starting", "docker ps --quiet | grep ."},
			{kumaBad, "returning", "true"},
			{kumaBad, "returning", fmt.Sprintf(part, "fresh") + ".part"},
			{kumaBad, "starting_old", "true"},
			{kumaBad, "starting_old", "docker ps --quiet | grep ."},
		} {
			if m.storeApp(kumaID).Update != cut.version {
				m.offers(cut.version)
			}
			m.press(kumaID, "update")
			m.reaches(cut.step, cut.when)
			m.powerCut()
			reason := "app_update_interrupted"
			if cut.version == kumaBad {
				reason = "app_unhealthy" // it was known before
			}
			t.Logf("cut in %s, when %s", cut.step, cut.when)
			m.wentBack(reason)
			same()
		}

		// And then it works, on the same port and with the same people.
		m.offers(kumaNew)
		m.press(kumaID, "update")
		m.ends(kumaID, "running", "")
		m.runs(kumaNew)
		same()
		m.restart()
		m.runs(kumaNew)

		// The way back is kept for seven days.
		if got := m.run(copies); !strings.Contains(got, ".acasa-back-") {
			t.Errorf("no copy is left: %q", got)
		}
		m.run("timedatectl set-ntp false; date -s '+6 days' >/dev/null; systemctl restart acasa-hostd; sleep 20")
		if got := m.run(copies); !strings.Contains(got, ".acasa-back-") {
			t.Errorf("the copy went too early: %q", got)
		}
		m.run("date -s '+2 days' >/dev/null; systemctl restart acasa-hostd")
		m.run("for i in $(seq 60); do [ -z \"$(" + copies + ")\" ] && exit 0; sleep 1; done; ls -A " + home + "/apps; exit 1")
		m.want("docker images --format '{{.Repository}}' | wc -l", "1")
		same()

		// Deleting the app takes its copies, too.
		m.signIn()
		m.offers(kumaBad)
		m.press(kumaID, "update")
		m.ends(kumaID, "running", "app_update_failed")
		if got := m.run(copies); got == "" {
			t.Error("no copy is left")
		}
		if code, text := m.api("cookies", "POST", "store/apps/"+kumaID+"/delete", "password", phrase); code != "202" {
			t.Fatalf("deleting: %s %s", code, text)
		}
		m.ends(kumaID, "not_installed", "")
		m.want("for c in $(docker ps --all --quiet); do docker inspect $c >/dev/null 2>&1 && echo $c; done; docker images --all --quiet; ls -A "+home+"/apps "+home+"/hostd/app-updates | grep -v ':$' | grep . || true", "")
	})
}
