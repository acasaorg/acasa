package vm

import (
	"strings"
	"testing"
)

const unitsDir = "/etc/systemd/system/"

// refuses checks that installing stops with this text, before any change.
func (m *machine) refuses(says string) {
	m.t.Helper()
	// Everything that the installer could change, with the time of the last change.
	state := "find /etc /usr/local /usr/lib/systemd/system /var/lib/acasa -printf '%p %l %u %m %s %T@\\n' 2>/dev/null | sort | sha256sum; systemctl list-units --all --no-legend 'acasa*'"
	before := m.run(state)
	if out, err := m.try(install); err == nil || !strings.Contains(out, says) {
		m.t.Errorf("it doesn't refuse with %q: %v\n%s", says, err, out)
	}
	m.want(state, before)
}

// TestForeignFiles has files with acasa's names that belong to somebody else.
func TestForeignFiles(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system)
		const service = "[Service]\nExecStart=/usr/bin/sleep infinity\n[Install]\nWantedBy=multi-user.target\n"
		put := func(path, text string) {
			m.run("mkdir -p $(dirname " + path + ") && printf %s " + quote(text) + " > " + path)
		}

		for path, text := range map[string]string{
			unitsDir + "acasad.service":                   service,
			unitsDir + "acasad.socket.d/port.conf":        "[Socket]\nListenStream=127.0.0.1:81\n",
			"/usr/lib/systemd/system/acasa-hostd.service": service,
			"/usr/local/bin/acasa.new":                    "mine",
			"/etc/sysusers.d/acasa.conf":                  "u acasa 555\n",
		} {
			put(path, text)
			if name := path[strings.LastIndex(path, "/")+1:]; strings.HasSuffix(name, ".service") {
				m.run("systemctl daemon-reload && systemctl enable --now " + name)
				m.refuses(path)
				m.want("systemctl is-active "+name, "active")
				m.run("systemctl disable --now " + name)
			} else {
				m.refuses(path)
			}
			m.run("rm " + path + " && systemctl daemon-reload")
		}
		m.run("ln -s /srv " + home)
		m.refuses(home + " must be a folder")
		m.run("rm " + home + " && groupadd --system acasa")
		m.refuses("has a group acasa")
		if out, err := m.try("flock /run/acasa-command.lock " + install); err == nil || !strings.Contains(out, "another command") {
			t.Errorf("two commands at once: %v", err)
		}

		// The power went away between the group and the user.
		put("/etc/sysusers.d/acasa.conf", "# The user of acasad. It can't sign in.\nu acasa - \"acasa\" /var/lib/acasa/core\n")
		const override = "[Socket]\nBacklog=64\n"
		put(unitsDir+"acasad.socket.d/override.conf", override) // as "systemctl edit" does
		m.run(install + " --port 8080")
		m.want(health+":8080/", "200")
		m.want("systemctl show --property=Backlog acasad.socket", "Backlog=64")

		// Somebody replaced one unit after the installation.
		put(unitsDir+"acasa-hostd.service", service)
		put("/usr/local/bin/acasa.new", "mine")
		m.run("systemctl daemon-reload && systemctl restart acasa-hostd")
		out := m.run("acasa uninstall")
		for _, path := range []string{unitsDir + "acasa-hostd.service", unitsDir + "acasad.socket.d", "/usr/local/bin/acasa.new"} {
			if !strings.Contains(out, path+"\n") {
				t.Errorf("uninstall doesn't say that %s is still there:\n%s", path, out)
			}
		}
		m.want("systemctl is-active acasa-hostd; systemctl is-enabled acasa-hostd", "active\nenabled")
		m.want("cat "+unitsDir+"acasa-hostd.service /usr/local/bin/acasa.new", service+"mine")
		m.want("cd "+unitsDir+" && ls -d acasa* acasad.socket.d/*", "acasa-hostd.service\nacasad.socket.d\nacasad.socket.d/override.conf")
		m.want("cat "+unitsDir+"acasad.socket.d/override.conf", strings.TrimSpace(override))
		m.want("ls -d /usr/local/bin/acasa "+home+"/releases 2>/dev/null || true", "")

		m.run("systemctl disable --now acasa-hostd && rm " + unitsDir + "acasa-hostd.service /usr/local/bin/acasa.new")
		m.run(install)
		m.want(health+"/", "200")
	})
}

// TestInterruptedUninstall has the programs on another disk than the units. The
// power goes away when that disk is saved, and the one of the system isn't.
func TestInterruptedUninstall(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := withRelease(t, system, 2<<30)
		const disk = "/dev/disk/by-id/virtio-extra0"
		m.run("mkfs.ext4 -q " + disk + " && mkdir " + home + " && echo '" + disk + " " + home + " ext4 noexec 0 2' >> /etc/fstab && systemctl daemon-reload && mount " + home)
		m.refuses("noexec")
		m.run("sed -i 's/ ext4 noexec / ext4 defaults /' /etc/fstab && systemctl daemon-reload && mount -o remount,exec " + home)
		m.run(install)
		m.run("acasa version && chattr +i " + home + "/releases/current/bin/acasad && sync")

		// The uninstall stops at the program that can't be deleted.
		m.run("! acasa uninstall && sync --file-system " + home)
		m.powerCut()
		m.run("systemctl is-system-running --wait >/dev/null || true")
		m.want("ls "+home+"/releases/current/bin", "acasa\nacasad")
		m.want("find /etc/systemd/system -name 'acasa*'", "")
		m.want("systemctl list-units --all --no-legend 'acasa*'", "")

		m.run("chattr -i " + home + "/releases/current/bin/acasad && acasa uninstall")
		m.want("ls -d "+home+"/releases /usr/local/bin/acasa 2>/dev/null || true", "")
		m.run(install)
		m.want(health+"/", "200")
	})
}
