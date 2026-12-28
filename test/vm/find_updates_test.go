package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// These versions trust the test key, and look for new ones at this address.
const (
	site      = "/root/site"
	oldOne    = "v99.0.0"
	newOne    = "v99.1.0"
	published = "/root/acasa-" + newOne + "-linux-amd64.tar.gz"
)

// withSite installs v99.0.0 and starts a website that has v99.1.0.
func withSite(t *testing.T, system string) *machine {
	t.Helper()
	m := boot(t, system)
	m.put("../../.dev/releases/acasa-"+oldOne+"-linux-amd64.tar.gz", "/root/old.tar.gz")
	m.put("../../.dev/releases/acasa-"+newOne+"-linux-amd64.tar.gz", "/root/new.tar.gz")
	m.put("../../.dev/releases/testsite", "/root/testsite")
	m.owns(m.run("chmod +x /root/testsite; tar -C /root -xzf /root/old.tar.gz; " + install))
	m.run("cp /root/new.tar.gz " + published)
	m.publish(1)
	m.serve()
	m.signIn()
	return m
}

// publish signs a list with what is in the archive now.
func (m *machine) publish(number int) {
	m.t.Helper()
	m.run(fmt.Sprintf("/root/testsite -folder %s -version %s -number %d %s", site, newOne, number, published))
}

func (m *machine) serve() {
	m.t.Helper()
	m.run("chcon -t bin_t /root/testsite 2>/dev/null || true") // SELinux: or systemd may not start it
	m.run("systemd-run --quiet --collect --unit=site /root/testsite -folder " + site + " -listen 127.0.0.1:9000; sleep 1")
}

func (m *machine) signIn() {
	m.t.Helper()
	m.want(health+"/api/v1/session --cookie-jar /root/cookies -H 'Content-Type: application/json' --data "+
		quote(fmt.Sprintf(`{"name":%q,"password":%q}`, owner, phrase)), "200")
}

type updates struct {
	Installed string
	Offer     *struct{ Version string }
	Result    *struct {
		Number int64
		From   string
		To     string
		Worked bool
		Reason string
	}
	Job *struct {
		State, Step string
		Done, Total int64
		ErrorCode   string `json:"error_code"`
	}
}

// ask sends something to the API as Ana, and expects success.
func (m *machine) ask(method, path, body string) (out updates) {
	m.t.Helper()
	text := m.run("curl -sS --fail-with-body --max-time 30 --cookie /root/cookies -X " + method +
		" -H 'Content-Type: application/json' --data " + quote(body) + " http://127.0.0.1/api/v1/updates" + path)
	if text != "" {
		must(m.t, json.Unmarshal([]byte(text), &out))
	}
	return out
}

func (m *machine) start() {
	m.t.Helper()
	m.ask("POST", "/start", fmt.Sprintf(`{"version":%q,"password":%q}`, newOne, phrase))
}

// until waits for a state. While acasa is replaced, nobody answers.
func (m *machine) until(what string, is func(updates) bool) updates {
	m.t.Helper()
	var text string
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(300 * time.Millisecond) {
		var err error
		text, err = m.try("curl -sS --fail --max-time 5 --cookie /root/cookies http://127.0.0.1/api/v1/updates")
		var now updates
		if err == nil && json.Unmarshal([]byte(text), &now) == nil && is(now) {
			return now
		}
	}
	m.t.Fatalf("%s never comes: %s\n%s", what, text, m.run("journalctl --boot --no-pager --lines 60 --unit 'acasa*'"))
	return updates{}
}

func failedWith(code string) func(updates) bool {
	return func(now updates) bool {
		return now.Job != nil && now.Job.State == "failed" && now.Job.ErrorCode == code
	}
}

func isHalf(now updates) bool {
	return now.Job != nil && now.Job.Done > 0 && now.Job.Done == now.Job.Total/2
}

// TestUpdateFromTheWebInterface does what an admin does in the browser.
func TestUpdateFromTheWebInterface(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withSite(t, system)
		if now := m.ask("POST", "/look", "{}"); now.Offer == nil || now.Offer.Version != newOne {
			t.Fatalf("nothing is offered: %+v", now)
		}
		logged := func(action, result string) string {
			return "grep '\"" + action + "\"' " + home + "/hostd/audit.jsonl | grep -c '\"result\":\"" + result + "\"' || true"
		}

		// The archive isn't the one that the plan names. It has the same size.
		archive := site + "/" + newOne + "/acasa-" + newOne + "-linux-amd64.tar.gz"
		m.run("python3 -c 'f = open(\"" + archive + "\", \"r+b\"); f.seek(5000000); f.write(b\"another\")'")
		m.start()
		m.until("the refusal", failedWith("update_untrusted"))
		m.want("ls -A "+home+"/hostd/download", "")
		m.want(logged("start-update", "refused"), "1")
		m.is(oldOne)

		// A version that doesn't work, and one that can't even be unpacked.
		m.run("mkdir /root/broken && cd /root/broken && tar xzf /root/new.tar.gz && cd acasa\n" +
			fmt.Sprintf(program("exit 1"), "acasad") + "\ncd .. && tar czf " + published + " acasa")
		m.publish(2)
		m.ask("POST", "/look", "{}")
		m.start()
		now := m.until("the way back", failedWith("went_back"))
		if now.Installed != oldOne || now.Result == nil || now.Result.Worked {
			t.Fatalf("after a broken version: %+v", now)
		}
		m.is(oldOne)
		m.run("head -c 1000000 /dev/urandom > " + published)
		m.publish(3)
		m.ask("POST", "/look", "{}")
		m.start()
		before := now.Result.Number
		now = m.until("the way back", func(now updates) bool {
			return failedWith("went_back")(now) && now.Result != nil && now.Result.Number > before
		})
		t.Logf("a damaged archive: %s", now.Result.Reason)
		m.is(oldOne)
		m.want("systemctl --failed --no-legend", "")

		// The power goes away in the middle of the download.
		m.run("cp /root/new.tar.gz " + published + "; touch " + site + "/slow; systemctl reset-failed")
		m.publish(4)
		m.run("sync") // or the website itself loses its archive, as on Btrfs
		m.ask("POST", "/look", "{}")
		m.start()
		m.until("half of it", isHalf)
		m.powerCut()
		m.run("systemctl is-system-running --wait >/dev/null || true")
		m.serve()
		m.until("the question for the password", failedWith("proof_gone"))
		m.is(oldOne)

		// The disk fills up during the download, so the update can't even begin.
		m.start()
		m.until("half of it", isHalf)
		m.run("fallocate -l $(($(df --output=avail -B1 " + home + " | tail -1) - 300000000)) /root/full; rm " + site + "/slow")
		before = now.Result.Number
		now = m.until("the reason", func(now updates) bool {
			return failedWith("went_back")(now) && now.Result != nil && now.Result.Number > before
		})
		if !strings.Contains(now.Result.Reason, "MB are free") || now.Result.From != oldOne || now.Result.To != newOne {
			t.Errorf("a full disk: %+v", now.Result)
		}
		m.want("ls -A "+home+"/hostd/download", "")
		m.is(oldOne)
		m.run("rm /root/full; sync; touch " + site + "/slow") // Btrfs frees the space with the sync

		// Then only the connection breaks, and the browser is closed.
		m.start()
		m.until("half of it", isHalf)
		m.run("rm " + site + "/slow")
		now = m.until("the new version", func(now updates) bool { return now.Installed == newOne && now.Job == nil && now.Result != nil })
		if !now.Result.Worked || now.Result.To != newOne {
			t.Errorf("the result: %+v", now.Result)
		}
		m.is(newOne)
		m.want("ls -A "+home+"/hostd/download", "")
		m.want("systemctl --failed --no-legend", "")

		// A start of the server never starts an update.
		m.restart()
		m.is(newOne)
		m.want(logged("update-acasa", "done"), "1")
		m.want("systemctl show --property ActiveEnterTimestamp --value acasa-get-update.service", "")
	})
}

// TestUpdateInTheTerminal is for whoever can't reach the web interface.
func TestUpdateInTheTerminal(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withSite(t, system)
		m.run("systemctl stop site")
		if out, err := m.try("acasa update"); err == nil || !strings.Contains(out, "can't be reached") {
			t.Errorf("without the website: %v", err)
		}
		m.run("touch " + site + "/slow")
		m.serve()
		if _, err := m.try("timeout 5 acasa update"); err == nil {
			t.Error("a slow download ended")
		}
		m.want("du --apparent-size -b "+home+"/updater/download-* | cut -f1", m.run("echo $(($(stat -c %s "+published+") / 2))"))
		m.want(version, oldOne)
		m.run("rm " + site + "/slow")
		if out := m.run("acasa update"); !strings.Contains(out, "acasa "+newOne+" is running") {
			t.Errorf("it says %s", out)
		}
		m.is(newOne)
		if out := m.run("acasa update"); !strings.Contains(out, "no newer version") {
			t.Errorf("again: %s", out)
		}
		m.run("rm -r " + site + "/stable; systemctl stop site")
		m.want("systemctl --failed --no-legend", "")
	})
}
