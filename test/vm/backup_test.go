package vm

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	// A space in the name, because systemd reads the path, too.
	backups = "/mnt/back up"
	plugIn  = "mkdir -p '" + backups + "' && mount /dev/disk/by-id/virtio-extra0 '" + backups + "'"
	fill    = `fill() { n=0; for size in 512M 64M 8M 1M 64K; do while fallocate -l $size "$1/fill$((n++))" 2>/dev/null; do :; done; done; }; `
)

// TestBackup makes backups on a second disk, reads them back, and takes the
// power, the disk and the space away.
func TestBackup(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system, 2<<30)
		m.owns(m.run(install))
		m.put("../../.dev/backup-test", "/usr/local/bin/backup-test")
		m.put("../../bin/acasa-restic", "/usr/local/bin/acasa-restic")
		m.run("chmod 755 /usr/local/bin/backup-test /usr/local/bin/acasa-restic; mkfs.ext4 -q /dev/disk/by-id/virtio-extra0; " + plugIn +
			"; mkdir -m 700 '" + backups + "/acasa'; backup-test create '" + backups + "/acasa'; sync")

		// What restic can do in its unit.
		const seen = "Uid: 0\nNoNewPrivs: 1\nCapEff: 0000000000000000\nCapBnd: 0000000000000000\n" +
			"sees /var/lib/acasa false\nsees /etc false\nsees /root false\nsees /home false\nsees /repository true\nsees /files/hostname true\n" +
			"writes / false\nwrites /usr false\nwrites /etc false\nwrites /root false\nwrites /files false\nwrites /repository "
		for _, c := range [][2]string{{"read", "false"}, {"write", "true"}} {
			got := strings.Split(m.run("backup-test limits "+c[0]), "\n")
			want := strings.Split(seen+c[1]+"\nnetwork false\ninput KEY", "\n")
			slices.Sort(got) // the order of the first lines is up to Linux
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("restic with the right to %s: %q\nwant %q", c[0], got, want)
			}
		}

		// The key is in no argument, no environment, no log, and nowhere acasad can read.
		m.run(`key=$(grep -o '[A-Z0-9-]\{34\}' /root/place.json); [ ${#key} = 34 ]
			(backup-test make > /root/good; touch /root/made) & rounds=0
			while [ ! -e /root/made ]; do
				! grep -sqF "$key" /proc/[0-9]*/cmdline /proc/[0-9]*/environ --exclude-dir=self || { [ "$(grep -slF "$key" /proc/[0-9]*/cmdline | xargs -r dirname | xargs -rI{} cat {}/comm | grep -v grep)" = "" ]; }
				rounds=$((rounds+1))
			done; [ $rounds -gt 5 ]
			journalctl --sync; ! journalctl | grep -F "$key"; ! grep -rF "$key" ` + home + `; sync`)
		first := m.run("cat /root/good")
		m.want("ls "+home+"/core | grep -v metrics | grep -v '^acasa.db-'", "acasa.db\ngateway-seal.key\npairing-certs")
		m.want("ls "+home+"/backup", "lock\nroot\nserver-id")
		m.want("stat -c '%U %a' "+home+"/backup", "root 700")

		// The plug, at many moments. What counted as a backup before is still one.
		for _, after := range []time.Duration{300, 800, 1500, 2300, 3200, 4500, 6000} {
			m.run("systemd-run --quiet --collect --unit=cut backup-test make")
			time.Sleep(after * time.Millisecond)
			m.powerCut()
			m.run("systemctl is-system-running --wait >/dev/null || true; " + plugIn)
			last := m.run("backup-test make")
			m.run("sync")
			m.want("ls "+home+"/backup", "lock\nroot\nserver-id")
			if good := strings.Split(m.run("backup-test check"), "\n"); !slices.Contains(good, first) || !slices.Contains(good, last) {
				t.Errorf("after %v ms, %s and %s are not in %v", int64(after), first, last, good)
			}
		}

		// The disk with the backups is full, before and while restic writes.
		refuses := func(why string) {
			t.Helper()
			if out, err := m.try("backup-test make"); err == nil || !strings.Contains(out, why) {
				t.Errorf("want %q: %v", why, err)
			}
			m.want("ls "+home+"/backup", "lock\nroot\nserver-id")
		}
		m.run(fill + "fill '" + backups + "'")
		refuses("too little space")
		m.run("backup-test check && rm '" + backups + "'/fill*")
		for _, wait := range []string{"1", "2", "2.5"} {
			m.run(fill + "(backup-test make || true) & sleep " + wait + "; fill '" + backups + "'; wait")
			m.run("backup-test check; rm '" + backups + "'/fill*; backup-test make")
		}

		// The server's own disk is full.
		m.run("mkdir /root/fill; " + fill + "fill /root/fill; rm -f $(ls -S /root/fill/* | sed -n '/fill/p' | tail -n 3)")
		refuses("too little space")
		m.want(health+"/", "200")
		m.run("rm -r /root/fill")

		// Without the disk, nothing gets into the empty folder.
		m.run("umount '" + backups + "'; mkdir '" + backups + "/acasa'")
		refuses("Is the disk connected?")
		m.want("ls -A '"+backups+"/acasa'", "")
		m.run("rmdir '" + backups + "/acasa'")
		refuses("Is the disk connected?")
		m.run(plugIn)

		// acasa works with a database from a backup, and everybody signs in again.
		m.signsIn(owner, phrase)
		accounts := m.run("backup-test fetch " + first + " /root/restored.db")
		if !strings.Contains(accounts, `"name":"`+owner+`","role":"admin"`) {
			t.Errorf("accounts %s", accounts)
		}
		m.run("systemctl stop acasad.socket acasad.service; rm " + home + "/core/acasa.db*; install -o acasa -g acasa -m 600 /root/restored.db " + home + "/core/acasa.db")
		m.want("python3 -c \"import sqlite3; print(sqlite3.connect('/root/restored.db').execute('select count(*) from sessions').fetchone()[0])\"", "0")
		m.run("systemctl start acasad.socket acasad.service")
		m.signsIn(owner, phrase)
		m.run("backup-test make")
	})
}
