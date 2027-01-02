package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const uptimeKumaManifestJSON = `{
  "id": "uptime-kuma",
  "name": "Uptime Kuma",
  "description": "Watches your websites and services, and tells you when one stops working.",
  "category": "monitoring",
  "version": "2.5.13",
  "source": "https://github.com/louislam/uptime-kuma",
  "maintainers": ["acasa-test"],
  "web": {"service": "uptime-kuma", "port": 3001},
  "healthCheck": {"path": "/api/entry-page"},
  "data": ["data"],
  "minimumMemoryMB": 256,
  "gpu": "none",
  "networkIdentity": false
}`

const uptimeKumaComposeYAML = `services:
  uptime-kuma:
    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e
    restart: unless-stopped
    environment:
      UPTIME_KUMA_DB_TYPE: sqlite
    volumes:
      - ${APP_DATA}/data:/app/data
`

const privilegedComposeYAML = `services:
  uptime-kuma:
    image: docker.io/louislam/uptime-kuma:2.5.13@sha256:d4cc60d8f4f2b103425ae4206ddbb2f2cc8f01b3280c7b9f9b4f1a5dc9eb279e
    privileged: true
    volumes:
      - ${APP_DATA}/data:/app/data
`

// TestAppLifecycle verifies Roadmap Task 1 end-to-end with real Docker and
// bundled acasa-compose: Docker-down startup, privileged/signature/rollback
// refusals, Uptime Kuma install, data persistence across stop/start, and clean
// removal with and without data deletion.
func TestAppLifecycle(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := bootWithMemory(t, system, 2048)

		// Install the TEST_SITE build so acasa-hostd trusts the test catalogue key
		// and bundles acasa-compose.
		m.put("../../.dev/releases/acasa-v99.1.0-linux-amd64.tar.gz", "/root/acasa.tar.gz")
		m.run("tar -C /root -xzf /root/acasa.tar.gz")
		out := m.run(install)
		code := codeIn(t, out)
		if got := m.send("setup", "code", code, "name", "Ana", "password", "seven quiet windows at night"); got != "200" {
			t.Fatalf("setup answered %s", got)
		}

		// Copy test-only gRPC helper and Uptime Kuma payloads.
		m.put("../../.dev/appctl-test", "/root/appctl")
		m.run("chmod 0700 /root/appctl")
		m.run("cat > /root/manifest.json <<'EOF'\n" + uptimeKumaManifestJSON + "\nEOF")
		m.run("cat > /root/compose.yaml <<'EOF'\n" + uptimeKumaComposeYAML + "EOF")
		m.run("cat > /root/privileged.yaml <<'EOF'\n" + privilegedComposeYAML + "EOF")

		// 1. Core starts without Docker, even if /var/lib/acasa/apps was absent
		// (e.g. upgrading from a pre-Task-1 server); InstallApp refuses with DOCKER_UNAVAILABLE.
		m.run("systemctl stop acasa-hostd && rm -rf /var/lib/acasa/apps && systemctl start acasa-hostd")
		m.want("systemctl is-active acasa-hostd", "active")
		m.want("stat -c '%U:%G %a' /var/lib/acasa/apps", "root:root 700")
		if out, err := m.try("/root/appctl install uptime-kuma 2.5.13 1 /root/manifest.json /root/compose.yaml"); err == nil || !strings.Contains(out, "DOCKER_UNAVAILABLE") {
			t.Fatalf("expected DOCKER_UNAVAILABLE without Docker, got (%q, %v)", out, err)
		}

		// Install Docker inside the VM (never touches the host).
		if _, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq docker.io && systemctl enable --now docker", nil); err != nil {
			t.Fatalf("install docker.io: %v", err)
		}
		m.want("systemctl is-active docker", "active")

		// 2. Validly signed privileged app must be refused and start no container.
		if out, err := m.try("/root/appctl install uptime-kuma 2.5.13 5 /root/manifest.json /root/privileged.yaml"); err == nil || !strings.Contains(out, "COMPOSE_EXCEPTION") {
			t.Fatalf("expected COMPOSE_EXCEPTION for privileged app, got (%q, %v)", out, err)
		}
		m.want("docker ps -a -q", "")

		// 3. Bad signature and rolled-back sequence number must be refused.
		if out, err := m.try("/root/appctl --bad-sig install uptime-kuma 2.5.13 6 /root/manifest.json /root/compose.yaml"); err == nil || !strings.Contains(out, "CATALOGUE_UNTRUSTED") {
			t.Fatalf("expected CATALOGUE_UNTRUSTED for bad sig, got (%q, %v)", out, err)
		}
		if out, err := m.try("/root/appctl install uptime-kuma 2.5.13 4 /root/manifest.json /root/compose.yaml"); err == nil || !strings.Contains(out, "CATALOGUE_ROLLBACK") {
			t.Fatalf("expected CATALOGUE_ROLLBACK for seq 4 < 5, got (%q, %v)", out, err)
		}

		// 4. Install real Uptime Kuma 2.5.13 and verify loopback-only reachability and folder rights.
		instOut, err := m.within(15*time.Minute, "/root/appctl install uptime-kuma 2.5.13 6 /root/manifest.json /root/compose.yaml", nil)
		if err != nil {
			t.Fatalf("install uptime-kuma: %v\n%s", err, instOut)
		}
		port, ok := strings.CutPrefix(strings.TrimSpace(instOut), "port=")
		if !ok || port == "" {
			t.Fatalf("unexpected install output: %q", instOut)
		}
		m.want("stat -c '%U:%G %a' /var/lib/acasa/apps/uptime-kuma", "root:root 700")
		m.want(fmt.Sprintf("curl -sS --max-time 10 -o /dev/null -w '%%{http_code}' http://127.0.0.1:%s/api/entry-page", port), "200")
		if _, err := m.try(fmt.Sprintf("curl -sS --max-time 3 http://10.0.2.15:%s/api/entry-page", port)); err == nil {
			t.Errorf("uptime-kuma web port %s is reachable on non-loopback IP 10.0.2.15", port)
		}

		// 5. Data survives StopApp and offline StartApp (--pull never).
		m.run("test -f /var/lib/acasa/apps/uptime-kuma/data/kuma.db")
		m.run("printf 'keep-me-across-restart\\n' > /var/lib/acasa/apps/uptime-kuma/data/acasa-marker.txt")
		m.run("/root/appctl stop uptime-kuma")
		if _, err := m.try(fmt.Sprintf("curl -sS --max-time 3 http://127.0.0.1:%s/api/entry-page", port)); err == nil {
			t.Error("uptime-kuma still answered after StopApp")
		}
		checkAppState(t, m, "APP_STATE_STOPPED")

		startOut := m.run("/root/appctl start uptime-kuma")
		if strings.TrimSpace(startOut) != "port="+port {
			t.Fatalf("StartApp changed port: got %q, want port=%s", startOut, port)
		}
		m.want(fmt.Sprintf("curl -sS --max-time 10 -o /dev/null -w '%%{http_code}' http://127.0.0.1:%s/api/entry-page", port), "200")
		m.want("cat /var/lib/acasa/apps/uptime-kuma/data/acasa-marker.txt", "keep-me-across-restart")
		m.run("test -f /var/lib/acasa/apps/uptime-kuma/data/kuma.db")
		checkAppState(t, m, "APP_STATE_RUNNING")

		// 6. RemoveApp(delete_data=false) removes containers while keeping data.
		m.run("/root/appctl remove uptime-kuma")
		m.want("docker ps -a -q", "")
		m.want("cat /var/lib/acasa/apps/uptime-kuma/data/acasa-marker.txt", "keep-me-across-restart")
		checkAppState(t, m, "APP_STATE_REMOVED")

		// 7. Nobody deletes the data without the password of an admin. TestAppStore does it with one.
		if out, err := m.try("/root/appctl --delete-data remove uptime-kuma"); err == nil || !strings.Contains(out, "NOT_APPROVED") {
			t.Fatalf("expected NOT_APPROVED without a plan, got (%q, %v)", out, err)
		}
		m.want("cat /var/lib/acasa/apps/uptime-kuma/data/acasa-marker.txt", "keep-me-across-restart")
	})
}

func checkAppState(t *testing.T, m *machine, want string) {
	t.Helper()
	raw := m.run("/root/appctl get uptime-kuma")
	var got struct {
		State string `json:"state"`
	}
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("parse get output %q: %v", raw, err)
	}
	if got.State != want {
		t.Errorf("GetApp state = %q, want %q (raw: %s)", got.State, want, raw)
	}
}
