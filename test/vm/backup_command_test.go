package vm

import (
	"strings"
	"testing"
)

// answers sits at the terminal, and writes the recovery key down.
const answers = `import os, pty, re, sys
pid, fd = pty.fork()
if pid == 0:
    os.execvp("acasa", ["acasa", "backup", "setup", "--folder", sys.argv[1]])
said, answered = "", 0
def saw(what):
    return re.search(what + r" $", said[answered:])
while True:
    try:
        part = os.read(fd, 4096).decode()
    except OSError:
        break
    if not part:
        break
    said += part
    group = saw(r"Type group (\d) of the key:")
    if saw("written it down\\."):
        answer = ""
    elif group:
        key = re.search(r"([A-Z0-9]{4}-){6}[A-Z0-9]{4}", said).group(0)
        answer = key.split("-")[int(group.group(1)) - 1]
    elif saw("Type yes to go on:"):
        answer = "yes"
    else:
        continue
    answered = len(said)
    os.write(fd, answer.encode() + b"\n")
print(said)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
`

// TestBackupCommand sets up backups as the owner does, lets systemd make them,
// and takes the disk away.
func TestBackupCommand(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system, 2<<30)
		m.owns(m.run(install))
		m.run("mkfs.ext4 -q /dev/disk/by-id/virtio-extra0; " + plugIn + "; cat > /root/answers.py <<'E'\n" + answers + "E")
		m.want("systemctl is-enabled acasa-backup.timer; systemctl is-active acasa-backup.timer", "enabled\nactive")
		report := func(what string) string {
			return "python3 -c \"import json; print(json.load(open('" + home + "/hostd/backup-status.json'))['" + what + "'])\""
		}

		// Nothing is set up, so the timer has nothing to do, and that is no failure.
		m.run("systemctl start acasa-backup.service")
		m.want("systemctl show -p Result -p ConditionResult --value acasa-backup.service", "success\nno")
		if out, err := m.try("acasa backup run"); err == nil || !strings.Contains(out, "acasa backup setup") {
			t.Errorf("without a setup: %v", err)
		}
		if out := m.run("acasa doctor | grep backups"); !strings.Contains(out, "aren't set up") {
			t.Errorf("the doctor says %q", out)
		}

		said := m.run("python3 /root/answers.py '" + backups + "/acasa'")
		if !strings.Contains(said, "was read back and is good") || strings.Contains(said, "same disk") {
			t.Errorf("setup said %s", said)
		}
		if said := m.run("python3 /root/answers.py /srv/backups"); !strings.Contains(said, "on the same disk") {
			t.Errorf("the system disk: %s", said)
		}
		m.want("acasa backup key | grep -c '^[A-Z0-9-]*$'", "2")
		// Back to the disk, with the key that the server still has.
		m.run("key=$(acasa backup key | grep -B1 earlier | head -1); printf 'yes\\n%s\\n' \"$key\" | acasa backup setup --folder '" + backups + "/acasa'")
		m.want(report("good"), "2")

		// At night, systemd does it.
		m.run("systemctl start acasa-backup.service")
		m.want(report("good"), "3")
		if out := m.run("acasa backup status"); !strings.Contains(out, "Good backups:     3") {
			t.Errorf("status: %s", out)
		}
		m.run(`key=$(acasa backup key | head -1); [ ${#key} = 34 ]; journalctl --sync
			! journalctl | grep -F "$key"; ! grep -rlF "$key" ` + home + ` --exclude-dir=backup`)
		m.want("stat -c '%U %a' "+home+"/backup "+home+"/backup/place.json "+home+"/hostd/backup-status.json", "root 700\nroot 600\nroot 600")

		// The disk is gone at night.
		m.run("umount '" + backups + "'; mkdir '" + backups + "/acasa'")
		if _, err := m.try("systemctl start acasa-backup.service"); err == nil {
			t.Error("a backup without the disk")
		}
		m.want("ls -A '"+backups+"/acasa'", "")
		m.want(report("problem"), "missing")
		if out := m.run("acasa doctor | grep backups"); !strings.Contains(out, "didn't work") {
			t.Errorf("the doctor says %q", out)
		}
		if out, err := m.try("acasa backup status"); err == nil || !strings.Contains(out, "Is the disk connected?") {
			t.Errorf("status without the disk: %v", err)
		}
		m.run("rmdir '" + backups + "/acasa'; " + plugIn + "; systemctl start acasa-backup.service; acasa backup status")

		// The power goes, and the next start brings everything back to work.
		m.run("systemctl start --no-block acasa-backup.service; sleep 1")
		m.powerCut()
		m.run("systemctl is-system-running --wait >/dev/null || true; " + plugIn + "; systemctl start acasa-backup.service; acasa backup status")
	})
}
