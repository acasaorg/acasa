package vm

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// longLog puts 100,000 entries into the audit log, one of an action that this
// version doesn't know, and half a line, as after a power cut.
const longLog = `
import json
file = "/var/lib/acasa/hostd/audit.jsonl"
last = max(json.loads(line)["number"] for line in open(file))
with open(file, "a") as f:
    for n in range(last + 1, last + 100001):
        f.write(json.dumps({"number": n, "time": "2026-12-25T06:00:00Z", "version": "v1.0.0", "action": "test", "result": "done"}) + "\n")
    f.write(json.dumps({"number": last + 100001, "time": "2026-12-25T06:00:00Z", "version": "v99.0.0", "action": "rotate-keys", "result": "postponed"}) + "\n")
    f.write('{"number": ')
`

// TestActivity reads the timeline of an installed acasa: after a power cut, while
// it happens, without acasa-hostd, and with a very long log.
func TestActivity(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		const name, phrase = "Ana", "seven quiet windows at night"
		if got := m.send("setup", "code", codeIn(t, m.run(install)), "name", name, "password", phrase); got != "200" {
			t.Fatalf("setup answers %s", got)
		}
		m.powerCut() // right after the setup
		m.run("systemctl is-system-running --wait >/dev/null || true")
		m.run("curl -sS --max-time 10 -c /root/cookies -o /dev/null --fail http://127.0.0.1/api/v1/session -H 'Content-Type: application/json' --data " +
			quote(fmt.Sprintf(`{"name": %q, "password": %q}`, name, phrase)))
		type page struct {
			Entries []struct {
				ID, By string
				Change struct{ Action, Result string }
			}
			Older    string
			HostDown bool `json:"host_unavailable"`
			Damaged  int  `json:"damaged_lines"`
		}
		read := func(query string) (p page) {
			t.Helper()
			must(t, json.Unmarshal([]byte(m.run("curl -sS --fail-with-body --max-time 10 -b /root/cookies 'http://127.0.0.1/api/v1/activity"+query+"'")), &p))
			return p
		}
		wantNewest := func(p page, action, result string) {
			t.Helper()
			if len(p.Entries) == 0 || p.Entries[0].Change.Action != action || p.Entries[0].Change.Result != result {
				t.Errorf("want %s %s first, got %+v", action, result, p)
			}
		}
		wantNewest(read(""), "claim-server", "done")

		// An open page hears about a change at once.
		m.run("systemd-run --quiet --unit=tab curl -sSN --max-time 60 -b /root/cookies -o /root/events http://127.0.0.1/api/v1/events; for i in $(seq 50); do grep -q ready /root/events 2>/dev/null && break; sleep 0.2; done")
		if out := m.run("curl -sS --max-time 10 -b /root/cookies -o /dev/null -w '%{http_code}' http://127.0.0.1/api/v1/password/change -H 'Content-Type: application/json' --data " +
			quote(fmt.Sprintf(`{"old_password": %q, "new_password": %q}`, phrase, phrase+" again"))); strings.TrimSpace(out) != "204" {
			t.Fatalf("changing the password answers %s", out)
		}
		m.run(`for i in $(seq 50); do grep '"type":"activity"' /root/events | grep -q '"result":"done"' && exit 0; sleep 0.2; done; cat /root/events; exit 1`)
		wantNewest(read(""), "change-password", "done")

		m.run("systemctl stop acasa-hostd")
		if p := read(""); !p.HostDown || len(p.Entries) != 0 {
			t.Errorf("without acasa-hostd: %+v", p)
		}
		m.run("cat > /root/long.py <<'EOF'" + longLog + "EOF")
		m.run("python3 /root/long.py; systemctl start acasa-hostd")
		m.run(`for i in $(seq 100); do curl -sS --max-time 10 -b /root/cookies http://127.0.0.1/api/v1/activity | grep -q host_unavailable || exit 0; sleep 0.2; done; exit 1`)
		first := read("")
		wantNewest(first, "rotate-keys", "postponed")
		if len(first.Entries) != 50 || first.Older == "" || first.Damaged != 1 {
			t.Errorf("a very long log: %d entries, %q, %d damaged", len(first.Entries), first.Older, first.Damaged)
		}
		if second := read("?before=" + first.Older); len(second.Entries) != 50 || second.Entries[0].ID == first.Entries[49].ID {
			t.Errorf("the second page: %+v", second)
		}
		m.want("systemctl --failed --no-legend", "")
	})
}
