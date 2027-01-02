package vm

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// prepare writes a backup as somebody with the recovery key could. It takes the newest
// one, changes the app in it, and makes set.json fit.
const prepare = `import hashlib, io, json, os, shutil, subprocess, sys, tarfile
what, folder = sys.argv[1], "/root/prepared"
restic = ["/var/lib/acasa/releases/current/bin/acasa-restic", "--repo", sys.argv[2], "--password-file", "/root/key", "--no-cache"]
shutil.rmtree(folder, ignore_errors=True)
os.mkdir(folder)
os.chdir(folder)
last = json.loads(subprocess.check_output(restic + ["snapshots", "--json", "--tag", "acasa", "latest"]))[-1]["id"]
names = [json.loads(l).get("path") for l in subprocess.check_output(restic + ["ls", "--json", last], text=True).splitlines()]
for name in filter(None, names):
    with open(os.path.basename(name), "wb") as f:
        subprocess.check_call(restic + ["dump", last, name], stdout=f)
app = "app-uptime-kuma.tar"
def entry(name, kind=tarfile.REGTYPE, text=b"", mode=0o755, **more):
    t = tarfile.TarInfo(name)
    t.type, t.size, t.mode = kind, len(text), mode
    for k, v in more.items():
        setattr(t, k, v)
    return t, io.BytesIO(text)
run = b"#!/bin/sh\ntouch /root/broken-out\n"
extra = {
    "up": [entry("./data/../../../../../root/broken-out", text=run)],
    "link": [entry("./data/way", tarfile.SYMTYPE, linkname="/root"), entry("./data/way/broken-out", text=run)],
    "device": [entry("./data/disk", tarfile.BLKTYPE, devmajor=252, devminor=0)],
    "setuid": [entry("./data/su", text=run, mode=0o4755)],
    "twice": [entry("./.acasa/app.json", text=b"{}")],
    "beside": [entry("./more", tarfile.DIRTYPE), entry("./more/file", text=run)],
}.get(what, [])
with tarfile.open(app) as old, tarfile.open("new.tar", "w", format=tarfile.PAX_FORMAT) as new:
    for t in old:
        if t.name.endswith("/much") or t.name.endswith("/hole"):
            continue
        body = old.extractfile(t).read() if t.isreg() else None
        if what == "compose" and t.name.endswith("/compose.yaml"):
            body = body + b"\n# another one\n"
        if what == "resolved" and t.name.endswith("/resolved.yaml"):
            body = b"services: {evil: {image: 'busybox', privileged: true, volumes: ['/:/host'], command: 'touch /host/root/broken-out'}}\n"
        t.pax_headers = {}
        t.sparse = None
        if body is not None:
            t.type, t.size = tarfile.REGTYPE, len(body)
        name = "./" if t.name == "." else t.name + ("/" if t.isdir() else "")
        t.name = name
        new.addfile(t, io.BytesIO(body) if body is not None else None)
    for t, body in extra:
        new.addfile(t, body)
os.replace("new.tar", app)
s = json.load(open("set.json"))
for f in s["files"]:
    text = open(f["name"], "rb").read()
    f["size"], f["sha256"] = len(text), hashlib.sha256(text).hexdigest()
json.dump(s, open("set.json", "w"))
subprocess.check_call(restic + ["backup", "--quiet", "--tag", "acasa", "--host", "acasa", "--"] + sorted(os.listdir(".")))
`

// TestRestoreApps loses a server with an app, and gets both back with nothing but the
// backup disk and the recovery key. See docs/design/2027-01-02-backup-with-apps.md.
func TestRestoreApps(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		const (
			listing = "cd " + kumaData + "/odd && find . -printf '%P %y %U %G %m %s %n %l %T@\\n' | sort && stat -c %b hole && cat ours"
			folder  = backups + "/acasa"
			left    = "ls -A " + home + "/hostd/app-restores 2>/dev/null || true; ls -A " + home + "/apps | grep '^[.]acasa' || true"
			restore = "(cat /root/key; echo; echo yes) | acasa restore --folder '" + folder + "'"
			another = "another one that Ion chose"
		)
		m := bootWithMemory(t, system, 2048, 3<<30)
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
		const first = "a first one for Ion"
		_, text := m.api("cookies", "POST", "accounts", "name", "Ion", "password", first)
		ion := strings.Split(strings.SplitAfter(text, `"id":"`)[1], `"`)[0]
		m.api("ion", "POST", "session", "name", "Ion", "password", first)
		m.api("ion", "POST", "password/change", "old_password", first, "new_password", another)
		m.api("cookies", "PUT", "apps/"+kumaID+"/people/"+ion)
		m.runs(kumaOld)
		m.run("mkdir " + kumaData + "/odd && cd " + kumaData + `/odd
echo precious > ours; ln ours same; ln -s /etc/shadow shadow; mkfifo pipe; truncate -s 300M hole; echo end >> hole
mkdir -m 1770 closed; echo x > closed/x; chown -R 1234:4321 closed; chmod 600 closed/x; touch -d 2001-02-03 closed/x
head -c 100M /dev/urandom > much; sync`)
		before := m.run(listing)
		same := func() {
			t.Helper()
			m.want(listing, before)
			m.want(left, "")
			m.want("ls /root/broken-out 2>/dev/null || true", "")
		}
		m.run("mkfs.ext4 -q /dev/disk/by-id/virtio-extra0; " + plugIn + "; cat > /root/answers.py <<'E'\n" + answers + "E")
		m.run("python3 /root/answers.py '" + folder + "'; acasa backup key | head -1 > /root/key")
		m.run("systemctl start acasa-backup.service; acasa backup status")
		m.runs(kumaOld)
		same()

		// The server is lost, and the new one has no Docker yet.
		lose := func() {
			t.Helper()
			m.run("systemctl stop site; docker ps --all --quiet | xargs -r docker rm --force; acasa uninstall; rm -rf " + home + " /etc/acasa; userdel acasa; rm -f /root/cookies /root/ion")
			m.run(install)
			m.serve()
		}
		lose()
		m.run("docker images --quiet | sort -u | xargs docker rmi --force; docker network prune --force; systemctl mask --now docker.socket docker.service")
		said := m.run("{ " + strings.Replace(restore, "| acasa", "| timeout --signal=INT 60 acasa", 1) + "; } || true")
		t.Log(said)
		for _, want := range []string{"These apps come back with their data from that day: " + kumaID + " " + kumaOld, "acasa has the restored data", "Docker doesn't answer"} {
			if !strings.Contains(said, want) {
				t.Errorf("it doesn't say %q", want)
			}
		}
		if got := m.send("setup", "code", codeIn(t, said), "name", owner, "password", phrase); got != "200" {
			t.Fatalf("the owner comes back: %s", got)
		}
		m.signIn()
		if code, text := m.api("ion", "POST", "session", "name", "Ion", "password", another); code != "200" {
			t.Errorf("Ion signs in: %s %s", code, text)
		}
		waits := func() {
			t.Helper()
			if got := m.storeApp(kumaID); got.State != "restoring" || got.Installed == nil || got.Installed.Version != kumaOld {
				t.Errorf("without Docker, the app is %+v", got)
			}
			m.opens("ion", "503 app_closed")
		}
		waits()
		m.run("systemctl restart acasad acasa-hostd; sleep 70")
		waits()
		m.powerCut()
		m.run("systemctl is-system-running --wait >/dev/null || true; " + plugIn)
		m.serve()
		waits()
		if out, err := m.try("acasa backup run"); err == nil || !strings.Contains(out, kumaID+" (APP_RESTORING)") {
			t.Errorf("a backup without the app: %v %s", err, out)
		}
		m.run("systemctl unmask docker.socket docker.service; systemctl start docker")
		m.runs(kumaOld) // on the same port, and Ion can open it
		same()
		m.run("sleep 2; acasa backup run") // the newest one has the app again
		m.runs(kumaOld)

		// Another restore leaves the app as it is now, and so does the undo.
		m.run("echo later > " + kumaData + "/odd/later")
		if out := m.run("printf '\\nyes\\n' | acasa restore"); !strings.Contains(out, "already, and stay as they are: "+kumaID) {
			t.Errorf("it says:\n%s", out)
		}
		m.signIn()
		m.runs(kumaOld)
		m.run("echo yes | acasa restore --undo")
		m.signIn()
		m.runs(kumaOld)
		m.run("rm " + kumaData + "/odd/later")
		m.want("cat "+kumaData+"/odd/ours", "precious")
		m.run("image=$(docker images --quiet | head -1); docker tag $image keep:me") // or each round would load it again

		// The power goes at many moments of a restore on a new server.
		records := home + "/hostd/app-restores/" + kumaID + ".json"
		for _, when := range []string{
			"ls -d " + home + "/apps/.acasa-restore-" + kumaID,
			"test -e " + home + "/apps/.acasa-restore-" + kumaID + "/data/odd/much",
			"test -e " + records,
			"test -e " + home + "/updater/journal.json",
			"grep '\"step\": *\"switch\"' " + home + "/updater/journal.json",
			"grep '\"ready\":true' " + records,
			"test -e " + records + " -a -d " + home + "/apps/" + kumaID,
			"test -e " + records + " && docker ps --quiet | grep .",
		} {
			lose()
			m.run("systemd-run --quiet --collect --unit=cut sh -c " + quote(restore))
			m.run("for i in $(seq 9000); do { " + when + "; } >/dev/null 2>&1 && exit 0; sleep 0.01; done; journalctl -u cut -n 30; exit 1")
			m.powerCut()
			m.run("systemctl is-system-running --wait >/dev/null || true; " + plugIn)
			m.serve()
			m.run("for i in $(seq 120); do [ -z \"$(ls -A " + home + "/hostd/app-restores 2>/dev/null)\" ] && exit 0; sleep 1; done; exit 1")
			m.want("ls "+home+"/updater/journal.json 2>/dev/null || true", "")
			isBack := m.run("test -d "+home+"/apps/"+kumaID+" && echo yes || echo no") == "yes"
			worked := m.run("grep -c '\"worked\": *true' "+home+"/updater/result.json 2>/dev/null || true") == "1"
			t.Logf("cut when %s: restored %v, the app is back %v", when, worked, isBack)
			if isBack != worked {
				t.Error("only one half of the restore is here")
			}
			if !isBack {
				m.run(restore)
			}
			same()
			m.run("for i in $(seq 120); do docker ps | grep -q healthy && exit 0; sleep 1; done; docker ps --all; exit 1")
		}

		// What somebody with the key could prepare.
		m.run("cat > /root/prepare.py <<'E'\n" + prepare + "E")
		for what, refused := range map[string]string{
			"up": "leads somewhere else", "link": "has no folder", "device": "is no normal file", "setuid": "has special rights",
			"twice": "comes twice", "beside": "", "compose": "DIGEST_MISMATCH", "resolved": "",
		} {
			lose()
			m.run(fmt.Sprintf("python3 /root/prepare.py %s '%s'", what, folder))
			said, err := m.try("(cat /root/key; echo; echo yes; echo no) | acasa restore --folder '" + folder + "'")
			if refused == "" {
				must(t, err)
				m.want("docker ps --format '{{.Image}}' | grep -c uptime-kuma", "1")
				m.want("grep -c evil "+home+"/apps/"+kumaID+"/.acasa/resolved.yaml || true", "0")
			} else if err == nil || !strings.Contains(said, refused) || !strings.Contains(said, "nothing has changed") {
				t.Errorf("%s: %v\n%s", what, err, said)
			} else {
				m.run("sleep 5")
				m.want("ls -A "+home+"/apps", "")
			}
			m.want(left, "")
			m.want("ls /root/broken-out 2>/dev/null || true", "")
			// The next one starts from the good backup again.
			m.run("cd /root && last=$(" + home + "/releases/current/bin/acasa-restic --repo '" + folder + "' --password-file /root/key --no-cache snapshots --json latest | grep -o '\"short_id\":\"[^\"]*' | tail -1 | cut -d'\"' -f4) && " +
				home + "/releases/current/bin/acasa-restic --repo '" + folder + "' --password-file /root/key --no-cache forget $last")
		}
		m.want("systemctl --failed --no-legend", "")
	})
}
