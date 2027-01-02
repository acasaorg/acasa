package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	network = "https://hs.home.test:8443"
	// Two people with a device each, and one device with a tag, which belongs to nobody.
	anaPhone, mariaPhone, robot = "9101", "9102", "9103"
)

// headscale makes a private network with a server of its own in the machine. The
// certificate comes from an authority that the machine trusts, as acasa wants it.
func (m *machine) headscale() {
	m.t.Helper()
	m.put("../../.dev/vm-tools/headscale", "/usr/local/bin/headscale")
	m.put("../../.dev/vm-tools/visitor", "/usr/local/bin/visitor")
	m.run(`chmod 0755 /usr/local/bin/headscale /usr/local/bin/visitor
mkdir -p /etc/headscale /var/lib/headscale && cd /etc/headscale
echo '127.0.0.1 hs.home.test' >> /etc/hosts
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 30 -subj '/CN=Test' -keyout ca.key -out ca.crt 2>/dev/null
openssl req -new -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -subj '/CN=hs.home.test' -keyout tls.key -out tls.csr 2>/dev/null
openssl x509 -req -days 30 -in tls.csr -CA ca.crt -CAkey ca.key -CAcreateserial -extfile <(echo 'subjectAltName=DNS:hs.home.test') -out tls.crt 2>/dev/null
cp ca.crt /usr/local/share/ca-certificates/test.crt && update-ca-certificates >/dev/null 2>&1
cat > policy.json <<'EOF'
{"tagOwners": {"tag:robot": ["maria@"]}, "acls": [{"action": "accept", "src": ["*"], "dst": ["*:*"]}]}
EOF
cat > config.yaml <<'EOF'
server_url: ` + network + `
listen_addr: 127.0.0.1:8443
metrics_listen_addr: ""
grpc_listen_addr: 127.0.0.1:50443
grpc_allow_insecure: false
tls_cert_path: /etc/headscale/tls.crt
tls_key_path: /etc/headscale/tls.key
noise: {private_key_path: /var/lib/headscale/noise.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48", allocation: sequential}
derp:
  server:
    enabled: true
    region_id: 999
    region_code: local
    region_name: Local
    verify_clients: false
    stun_listen_addr: 127.0.0.1:3478
    private_key_path: /var/lib/headscale/derp.key
    automatically_add_embedded_derp_region: true
    ipv4: 127.0.0.1
    ipv6: none
  urls: []
  paths: []
  auto_update_enabled: false
disable_check_updates: true
database: {type: sqlite, sqlite: {path: /var/lib/headscale/db.sqlite, write_ahead_log: true}}
dns: {magic_dns: true, base_domain: tail.home.test, override_local_dns: false, nameservers: {global: []}}
policy: {mode: file, path: /etc/headscale/policy.json}
log: {level: warn, format: text}
unix_socket: /run/headscale.sock
unix_socket_permission: "0700"
EOF
cat > /etc/systemd/system/headscale.service <<'EOF'
[Service]
ExecStart=/usr/local/bin/headscale serve -c /etc/headscale/config.yaml
Restart=always
RestartSec=1
[Install]
WantedBy=multi-user.target
EOF
cat > /etc/systemd/system/visitor@.service <<'EOF'
[Unit]
After=headscale.service
[Service]
Environment=TS_NO_LOGS_NO_SUPPORT=true
EnvironmentFile=/etc/headscale/visitor-%i
ExecStart=/usr/local/bin/visitor -server ` + network + ` -key ${KEY} -name visitor-%i -state /var/lib/headscale/visitor-%i -listen 127.0.0.1:%i
Restart=always
RestartSec=1
[Install]
WantedBy=multi-user.target
EOF
systemctl daemon-reload
systemctl enable --quiet --now headscale
for i in $(seq 60); do headscale users list >/dev/null 2>&1 && break; sleep 1; done
for name in acasa ana maria; do headscale users create $name >/dev/null; done`)
	for port, flags := range map[string]string{anaPhone: "--user 2", mariaPhone: "--user 3", robot: "--user 3 --tags tag:robot"} {
		m.run("mkdir -p /var/lib/headscale/visitor-" + port + "; echo KEY=" + m.networkKey(flags) + " > /etc/headscale/visitor-" + port +
			"; systemctl enable --quiet --now visitor@" + port)
	}
}

// networkKey lets one device into the network.
func (m *machine) networkKey(flags string) string {
	m.t.Helper()
	var key struct{ Key string }
	text := m.run("headscale preauthkeys create --expiration 1h -o json " + flags)
	if err := json.Unmarshal([]byte(text), &key); err != nil || key.Key == "" {
		m.t.Fatalf("no key: %s %v", text, err)
	}
	return key.Key
}

type remote struct {
	State     string
	ErrorCode string `json:"error_code"`
	Addresses []struct{ URL string }
}

// turnsOn waits until acasa has an address in the network.
func (m *machine) turnsOn() (address string) {
	m.t.Helper()
	if now := m.remoteIs("connected"); len(now.Addresses) > 0 {
		return now.Addresses[0].URL
	}
	m.t.Fatal("it is connected without an address")
	return ""
}

// remoteIs waits until the page for remote access shows this state.
func (m *machine) remoteIs(state string) (now remote) {
	m.t.Helper()
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		_, text := m.api("cookies", "GET", "remote-access/config")
		now = remote{}
		if json.Unmarshal([]byte(text), &now) == nil && now.State == state {
			return now
		}
	}
	m.t.Fatalf("remote access never is %s: %+v\n%s", state, now, m.run("journalctl --boot --no-pager --lines 80 --unit 'acasa*' --unit headscale"))
	return now
}

// expires ends the key of a device in the network.
func (m *machine) expires(name string) {
	m.t.Helper()
	var nodes []struct {
		ID   json.RawMessage
		Name string `json:"given_name"`
	}
	text := m.run("headscale nodes list -o json")
	must(m.t, json.Unmarshal([]byte(text), &nodes))
	for _, n := range nodes {
		if n.Name == name {
			m.run("headscale nodes expire --force --identifier " + strings.Trim(string(n.ID), `"`))
			return
		}
	}
	m.t.Fatalf("no device has the name %s: %s", name, text)
}

// from asks as a device in the network, and returns the code and the start of the answer.
func (m *machine) from(device, url, flags string) string {
	out, err := m.try("curl -sS --max-time 20 --proxytunnel --proxy http://127.0.0.1:" + device + " " + flags + " -o /root/answer -w '%{http_code}' " + quote(url) +
		" 2>/dev/null; echo; head -c 300 /root/answer 2>/dev/null || true; rm -f /root/answer")
	if err != nil {
		return err.Error()
	}
	return strings.ReplaceAll(out, "\n", " ")
}

// gets waits until a device gets this answer. The network needs a moment after each start.
func (m *machine) gets(device, url, flags, want string) {
	m.t.Helper()
	var got string
	for end := time.Now().Add(2 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		if got = m.from(device, url, flags); strings.HasPrefix(got, want) {
			return
		}
	}
	m.t.Errorf("%s gets %q from %s, want %q", device, got, url, want)
}

// TestRemoteAccess opens acasa and an app from another device, through a real
// Headscale server. See docs/design/2027-01-02-first-remote-access.md.
func TestRemoteAccess(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := bootWithMemory(t, system, 2048)
		m.put("../../.dev/releases/acasa-"+newOne+"-linux-amd64.tar.gz", "/root/new.tar.gz")
		m.put("../../.dev/releases/testsite", "/root/testsite")
		m.owns(m.run("chmod +x /root/testsite; tar -C /root -xzf /root/new.tar.gz; " + install))
		m.run("/root/testsite -folder " + site + " -apps")
		m.serve()
		m.signIn()
		_, err := m.within(10*time.Minute, "export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq docker.io openssl ca-certificates", nil)
		must(t, err)
		m.press(kumaID, "install")
		m.ends(kumaID, "running", "")
		m.headscale()

		// Nothing of it runs before an admin wants it, and nothing is broken.
		const units = "acasa-headscale.socket acasa-headscale.service acasa-tailscale.socket acasa-tailscale.service"
		m.want("systemctl is-active "+units+" | sort -u || true", "inactive")
		m.want("systemctl is-failed "+units+" | sort -u || true", "inactive")
		m.run("acasa doctor >/root/doctor; ! grep -i 'remote access' /root/doctor")

		// A stolen session is not enough, and neither is root's word of acasad.
		connect := func(password string) (code, text string) {
			return m.api("cookies", "POST", "remote-access/connect", "provider", "headscale", "headscale_role", "client",
				"control_url", network, "hostname", "acasa", "auth_key", m.networkKey("--user 1"), "password", password)
		}
		if code, text := connect("not the right one"); code == "200" {
			t.Fatalf("a wrong password turns it on: %s", text)
		}
		m.want("systemctl is-active "+units+" | sort -u || true", "inactive")
		if code, text := connect(phrase); code != "200" {
			t.Fatalf("turning it on: %s %s", code, text)
		}
		at := m.turnsOn()
		app := at + ":8100"
		if at != "http://acasa.tail.home.test" {
			t.Errorf("the address is %q", at)
		}
		m.want("systemctl is-active acasa-headscale.service acasa-tailscale.service || true", "active\ninactive")
		m.want("stat -c '%a %U' /run/acasa-headscale.sock", "600 acasa")

		// Ana signs in from outside, and opens the app on the same name.
		signIn := func(name, password string) string {
			return "--cookie-jar /root/outside -H 'Content-Type: application/json' --data " + quote(fmt.Sprintf(`{"name":%q,"password":%q}`, name, password))
		}
		const inside = "--cookie /root/outside"
		m.gets(anaPhone, at+"/api/v1/health", "", "200")
		m.gets(anaPhone, app+"/", "", `401 {"code":"signed_out"}`)
		m.gets(anaPhone, at+"/api/v1/session", signIn(owner, phrase), "200")
		m.gets(anaPhone, app+"/api/entry-page", inside, "200")
		m.want("curl -sS --max-time 20 --proxytunnel --proxy http://127.0.0.1:"+anaPhone+" -H 'Accept: text/html' -o /dev/null -w '%{http_code} %{redirect_url}' "+app+"/",
			"303 "+at+"/?app="+kumaID)

		// Who isn't a person of the network gets nothing, also not the page to sign in.
		m.gets(robot, at+"/", "", "403")
		m.gets(robot, app+"/", "", "403")
		m.gets(anaPhone, at+"/", "-H 'Host: evil.example.org'", "421")
		address := m.run("headscale nodes list -o json | grep -o '100\\.64\\.[0-9.]*' | sort -u | tr '\\n' ' '")
		for _, ip := range strings.Fields(address) {
			if out, err := m.try("curl -sS --max-time 3 http://" + ip + "/"); err == nil {
				t.Errorf("%s answers somebody who isn't in the network: %s", ip, out)
			}
		}
		// Another program on the server can't pose as somebody from there.
		m.want("for s in /run/acasad/*.sock; do runuser -u nobody -- curl -sS --max-time 5 --unix-socket $s -H 'X-Acasa-Gateway-Token: guess' -H 'X-Acasa-Peer-Ref: 1' -o /dev/null -w '%{http_code}\\n' "+at+"/; done | sort -u", "403")
		if out, err := m.try("runuser -u nobody -- curl -sS --max-time 5 --unix-socket /run/acasa-headscale.sock http://x/ 2>&1"); err == nil || !strings.Contains(out, "ermission denied") && !strings.Contains(out, "connect") {
			t.Errorf("somebody else talks to the program: %s", out)
		}
		m.want("systemctl show -P SupplementaryGroups -P Group acasa-headscale.service | tr -d '\\n'", "")

		// One who guesses locks out themself, and nobody else.
		for range 7 {
			m.from(mariaPhone, at+"/api/v1/session", signIn(owner, "a guess"))
		}
		m.gets(mariaPhone, at+"/api/v1/session", signIn(owner, phrase), "429")
		m.gets(anaPhone, at+"/api/v1/session", signIn(owner, phrase), "200")

		// Each of them starts again, and then the whole server.
		everything := func(what string) {
			t.Helper()
			t.Log("after " + what)
			if got := m.turnsOn(); got != at {
				t.Errorf("after %s, the address is %q", what, got)
			}
			m.gets(anaPhone, at+"/api/v1/health", "", "200")
			m.gets(anaPhone, app+"/api/entry-page", inside, "200")
		}
		m.run("systemctl restart acasad")
		everything("a restart of acasad")
		m.run("systemctl kill --signal KILL acasa-headscale.service")
		everything("a crash of the program")
		m.run("systemctl restart headscale")
		everything("a restart of the network's server")
		m.restart()
		m.serve()
		everything("a restart of the server")

		// The network puts the server out, and the page says so. An admin turns it on
		// again, and it is the same device with the same name.
		m.expires("acasa")
		m.remoteIs("needs_admin")
		if code, text := connect(phrase); code != "200" {
			t.Fatalf("turning it on again: %s %s", code, text)
		}
		everything("another sign-in")

		// The app comes and goes with its door.
		m.press(kumaID, "stop")
		m.ends(kumaID, "stopped", "")
		m.gets(anaPhone, app+"/api/entry-page", inside, "503")
		m.press(kumaID, "start")
		m.ends(kumaID, "running", "")
		m.gets(anaPhone, app+"/api/entry-page", inside, "200")

		// Turning it off needs the password too, and ends what is open.
		if code, text := m.api("cookies", "POST", "remote-access/disconnect", "password", "not the right one"); code == "200" {
			t.Fatalf("a wrong password turns it off: %s", text)
		}
		m.run("systemd-run --quiet --unit=open curl -sS --max-time 300 --proxytunnel --proxy http://127.0.0.1:" + anaPhone +
			" --cookie /root/outside -N " + at + "/api/v1/events -o /root/events; sleep 5; systemctl is-active open")
		if code, text := m.api("cookies", "POST", "remote-access/disconnect", "password", phrase); code != "200" {
			t.Fatalf("turning it off: %s %s", code, text)
		}
		m.run("for i in $(seq 30); do systemctl is-active --quiet open || exit 0; sleep 1; done; exit 1")
		off := func() {
			t.Helper()
			m.want("systemctl is-active "+units+" | sort -u || true", "inactive")
			if got := m.from(anaPhone, at+"/api/v1/health", ""); strings.HasPrefix(got, "200") {
				t.Errorf("acasa still answers: %s", got)
			}
		}
		m.run("for i in $(seq 60); do systemctl is-active --quiet acasa-headscale.service || exit 0; sleep 1; done; exit 1")
		off()
		m.restart()
		m.want(health+"/api/v1/health", "200")
		off()

		// Nothing of it stays after acasa is gone.
		m.run("acasa uninstall")
		m.want("systemctl list-unit-files --no-legend 'acasa-headscale*' 'acasa-tailscale*' 'acasa-remote*' | wc -l", "0")
	})
}
