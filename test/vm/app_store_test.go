package vm

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

type storeApp struct {
	State      string
	CanInstall bool `json:"can_install"`
	Installed  *struct{ Version string }
	Job        *struct {
		State     string
		ErrorCode string `json:"error_code"`
	}
}

// storeApp returns an app as Ana sees it in the store.
func (m *machine) storeApp(id string) (out storeApp) {
	m.t.Helper()
	text := m.run("curl -sS --fail-with-body --retry 10 --retry-all-errors --max-time 30 --cookie /root/cookies http://127.0.0.1/api/v1/store/apps/" + id)
	must(m.t, json.Unmarshal([]byte(text), &out))
	return out
}

func (m *machine) press(id, action string) {
	m.t.Helper()
	m.run("curl -sS --fail-with-body --max-time 30 --cookie /root/cookies -H 'Content-Type: application/json' --data " +
		quote(`{"action":"`+action+`"}`) + " http://127.0.0.1/api/v1/store/apps/" + id + "/jobs")
}

// ends waits for the end of the work, and wants this state and error.
func (m *machine) ends(id, state, code string) {
	m.t.Helper()
	var now storeApp
	for end := time.Now().Add(15 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if now = m.storeApp(id); now.Job != nil && now.Job.State != "running" {
			break
		}
	}
	if now.Job == nil || now.State != state || now.Job.ErrorCode != code || (now.Job.State == "done") != (code == "") {
		m.t.Fatalf("got %+v with the job %+v, want %s %q\n%s", now, now.Job, state, code, m.run("journalctl --boot --no-pager --lines 40 --unit 'acasa*'"))
	}
}

// TestAppStore installs apps the way that a person does it, with the real Docker.
func TestAppStore(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		const (
			kuma   = "uptime-kuma"
			marker = home + "/apps/uptime-kuma/data/marker"
			page   = `curl -sS --max-time 10 -o /dev/null -w '%{http_code}' "http://$(docker port $(docker ps --quiet --filter label=com.docker.compose.project=acasa-uptime-kuma) 3001/tcp)/api/entry-page"`
		)
		m := bootWithMemory(t, system, 2048)
		m.put("../../.dev/releases/acasa-"+newOne+"-linux-amd64.tar.gz", "/root/new.tar.gz")
		m.put("../../.dev/releases/testsite", "/root/testsite")
		m.owns(m.run("chmod +x /root/testsite; tar -C /root -xzf /root/new.tar.gz; " + install))
		m.run("/root/testsite -folder " + site + " -apps")
		m.serve()
		m.signIn()

		// Without Docker, nothing starts, and the reason is clear.
		m.press(kuma, "install")
		m.ends(kuma, "not_installed", "docker_unavailable")
		_, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends docker.io", nil)
		must(t, err)

		// Full rights are refused, also with the right signature.
		m.press("jellyfin", "install")
		m.ends("jellyfin", "not_installed", "app_unsafe")
		m.want("docker ps --all --quiet", "")

		// acasad stops in the middle, and goes on by itself.
		m.press(kuma, "install")
		m.run("sleep 2; systemctl restart acasad")
		m.ends(kuma, "running", "")
		m.want(page, "200")
		m.run("echo precious > " + marker)

		m.press(kuma, "stop")
		m.ends(kuma, "stopped", "")
		m.want("docker ps --quiet", "")
		m.press(kuma, "start")
		m.ends(kuma, "running", "")
		m.want(page, "200")

		m.restart()
		for end := time.Now().Add(2 * time.Minute); m.storeApp(kuma).State != "running"; time.Sleep(time.Second) {
			if time.Now().After(end) {
				t.Fatalf("after a restart of the server: %+v", m.storeApp(kuma))
			}
		}

		// The data stays, and the app comes back also without the website.
		m.press(kuma, "remove")
		m.ends(kuma, "removed", "")
		m.want("docker ps --all --quiet", "")
		m.run("systemctl stop site 2>/dev/null || true")
		if now := m.storeApp(kuma); now.Installed != nil || !now.CanInstall {
			t.Errorf("after uninstalling: %+v", now)
		}
		m.press(kuma, "install")
		m.ends(kuma, "running", "")
		m.want("cat "+marker, "precious")
		if log := m.run("cat " + home + "/hostd/audit.jsonl"); !strings.Contains(log, "remove-app") {
			t.Error("the audit log doesn't know about it")
		}
	})
}
