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
	Update     string `json:"update_version"`
	Last       *struct {
		From, To, Reason string
		Worked           bool
	} `json:"last_update"`
	Job *struct {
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

// api sends fields as the person with these cookies, and returns the code and the answer.
func (m *machine) api(who, method, path string, pairs ...string) (code, answer string) {
	m.t.Helper()
	fields := map[string]string{}
	for i := 0; i < len(pairs); i += 2 {
		fields[pairs[i]] = pairs[i+1]
	}
	body, err := json.Marshal(fields)
	must(m.t, err)
	out := m.run("curl -sS --max-time 30 --cookie /root/" + who + " --cookie-jar /root/" + who + " -X " + method +
		" -H 'Content-Type: application/json' --data " + quote(string(body)) + " -w '\\n%{http_code}' http://127.0.0.1/api/v1/" + path)
	at := strings.LastIndex(out, "\n")
	return out[at+1:], out[:max(at, 0)]
}

// opens waits until the way to Uptime Kuma answers somebody like this.
func (m *machine) opens(who, want string) {
	m.t.Helper()
	var got string
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		got, _ = m.try("curl -sS --max-time 10 --cookie /root/" + who + " -o /root/answer -w '%{http_code}\\n' http://127.0.0.1:8100/api/entry-page && grep -o 'app_[a-z_]*' /root/answer || true")
		if got = strings.ReplaceAll(got, "\n", " "); strings.TrimRight(got, " ") == want || want == "200" && strings.HasPrefix(got, "200") {
			return
		}
	}
	m.t.Errorf("%s gets %q from the app, want %q", who, got, want)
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
		_, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq docker.io", nil)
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

		// The way in is the gateway, and only for somebody who may.
		const cookies, member = "cookies", "ion"
		m.opens(cookies, "200")
		m.want("curl -sS --max-time 10 http://127.0.0.1:8100/", `{"code":"signed_out"}`)
		m.want("curl -sS --max-time 10 -o /dev/null -H 'Accept: text/html' -w '%{http_code} %{redirect_url}' http://127.0.0.1:8100/", "303 http://127.0.0.1/?app=uptime-kuma")
		m.want("(curl -sS --include --http1.1 --max-time 5 --cookie /root/cookies -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Sec-WebSocket-Version: 13' "+
			"-H \"Sec-WebSocket-Key: $(head -c 16 /dev/urandom | base64)\" -H 'Origin: http://127.0.0.1:8100' --output - 'http://127.0.0.1:8100/socket.io/?EIO=4&transport=websocket' 2>/dev/null || true) | head -1 | tr -d '\\r'", "HTTP/1.1 101 Switching Protocols")
		const first, second = "a first one for Ion", "another one that Ion chose"
		code, text := m.api(cookies, "POST", "accounts", "name", "Ion", "password", first)
		var ion struct{ ID string }
		if err := json.Unmarshal([]byte(text), &ion); err != nil || code != "201" {
			t.Fatalf("a member: %s %s %v", code, text, err)
		}
		m.api(member, "POST", "session", "name", "Ion", "password", first)
		if code, text := m.api(member, "POST", "password/change", "old_password", first, "new_password", second); code != "204" {
			t.Fatalf("the member's own password: %s %s", code, text)
		}
		sees := func(want string) {
			t.Helper()
			if code, text := m.api(member, "GET", "store/apps/"+kuma); code != want {
				t.Errorf("the member gets %s %s, want %s", code, text, want)
			}
		}
		m.opens(member, "403 app_not_allowed")
		sees("404")
		if code, text := m.api(cookies, "PUT", "apps/"+kuma+"/people/"+ion.ID); code != "204" {
			t.Fatalf("giving the app: %s %s", code, text)
		}
		m.opens(member, "200")
		sees("200")

		m.press(kuma, "stop")
		m.ends(kuma, "stopped", "")
		m.want("docker ps --quiet", "")
		m.opens(cookies, "503 app_closed")
		m.press(kuma, "start")
		m.ends(kuma, "running", "")
		m.want(page, "200")

		m.restart()
		for end := time.Now().Add(2 * time.Minute); m.storeApp(kuma).State != "running"; time.Sleep(time.Second) {
			if time.Now().After(end) {
				t.Fatalf("after a restart of the server: %+v", m.storeApp(kuma))
			}
		}

		m.opens(cookies, "200")
		m.opens(member, "200")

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
		m.opens(cookies, "200")
		m.opens(member, "403 app_not_allowed") // uninstalling took it away

		// Deleting needs the password, also for a taken-over acasad.
		m.put("../../.dev/appctl-test", "/root/appctl")
		if out, err := m.try("chmod +x /root/appctl; /root/appctl --delete-data remove " + kuma); err == nil || !strings.Contains(out, "NOT_APPROVED") {
			t.Errorf("without a password: %q %v", out, err)
		}
		if code, text := m.api(cookies, "POST", "store/apps/"+kuma+"/delete", "password", first); code != "403" {
			t.Errorf("with a wrong password: %s %s", code, text)
		}
		m.want("cat "+marker, "precious")
		m.opens(cookies, "200")
		m.want("docker images --quiet | wc -l", "1")
		if code, text := m.api(cookies, "POST", "store/apps/"+kuma+"/delete", "password", phrase); code != "202" {
			t.Fatalf("deleting: %s %s", code, text)
		}
		m.ends(kuma, "not_installed", "")
		m.want("docker ps --all --quiet; docker images --all --quiet; docker volume ls --quiet; docker network ls --quiet --filter type=custom; ls -A "+home+"/apps", "")
		m.want("grep -c "+kuma+" "+home+"/hostd/apps.json || true", "0")
	})
}
