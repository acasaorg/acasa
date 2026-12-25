package vm

import (
	"fmt"
	"path"
	"testing"
)

// worker is the acasa-filed of one person, for the folder that holds everybody's files.
type worker struct {
	m      *machine
	socket string
}

func startWorker(m *machine, person, folder string) worker {
	m.t.Helper()
	name := fmt.Sprintf("files-%s-%s", person, path.Base(folder))
	w := worker{m, "/run/" + name + "/s"}
	m.run("systemd-run --quiet --uid=" + person + " --property=RuntimeDirectory=" + name +
		" /usr/local/bin/acasa-filed --folder " + folder + " --socket " + w.socket)
	m.run("curl -sS --retry 20 --retry-delay 1 --retry-all-errors -o /dev/null --unix-socket " + w.socket + " http://worker/health")
	return w
}

// answers sends a request and compares the status and the body.
func (w worker) answers(want, request string, body ...string) {
	w.m.t.Helper()
	command := "curl -sS --max-time 20 -w ' %{http_code}' --unix-socket " + w.socket + " " + quote("http://worker/files/"+request)
	if len(body) > 0 {
		command += " --data " + quote(body[0])
	}
	w.m.want(command+" | tr -d '\\n'", want)
}

// TestFileWorker has two people with a shared folder. The kernel decides what
// each may do, on ext4 and on Btrfs with the shared folder as a subvolume.
func TestFileWorker(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := boot(t, system, 2<<30)
		m.put("../../bin/acasa-filed", "/usr/local/bin/acasa-filed")
		m.run(`chmod 755 /usr/local/bin/acasa-filed
			command -v mkfs.btrfs >/dev/null || { apt-get update && apt-get install -y btrfs-progs; } >/dev/null 2>&1
			useradd --create-home maria; useradd --create-home ion
			groupadd family; groupadd board; gpasswd --add maria family; gpasswd --add ion family
			mkdir -p /srv/ext4 /srv/btrfs
			mkfs.btrfs --quiet /dev/disk/by-id/virtio-extra0
			mount /dev/disk/by-id/virtio-extra0 /srv/btrfs
			btrfs subvolume create /srv/btrfs/Family
			mkdir /srv/ext4/Family`)
		for _, folder := range []string{"/srv/ext4", "/srv/btrfs"} {
			t.Run(path.Base(folder), func(t *testing.T) {
				outer := m.t
				m.t = t
				defer func() { m.t = outer }()
				m.run("cd " + folder + ` && chmod 755 .
					chown root:family Family; chmod 2770 Family
					install -d -m 700 -o maria -g maria maria; install -d -m 700 -o ion -g ion ion
					install -d -m 770 -o maria -g board Board
					echo hers > maria/plan.txt; chown maria: maria/plan.txt
					echo his > ion/letter.txt; chown ion: ion/letter.txt; chmod 644 ion/letter.txt
					ln -s ../ion Family/Photos; ln -s /etc Family/Settings; sync`)
				maria, ion := startWorker(m, "maria", folder), startWorker(m, "ion", folder)

				// Nobody else can use a worker.
				if out, err := m.try("sudo -u ion curl -sS --unix-socket " + maria.socket + " http://worker/health"); err == nil {
					t.Errorf("ion reached the worker of maria: %s", out)
				}

				// The kernel refuses, also through a link of somebody else.
				ion.answers("his 200", "content?path=ion/letter.txt")
				for _, his := range []string{"ion", "Family/Photos"} {
					maria.answers(`{"code":"not_allowed"} 403`, "list?path="+his)
					maria.answers(`{"code":"not_allowed"} 403`, "content?path="+his+"/letter.txt")
					maria.answers(`{"code":"not_allowed"} 403`, "folders", `{"path":"`+his+`/New"}`)
					maria.answers(`{"code":"not_allowed"} 403`, "move", `{"from":"`+his+`/letter.txt","to":"maria/letter.txt"}`)
				}
				maria.answers(`{"code":"outside"} 403`, "content?path=Family/Settings/hostname")
				maria.answers(`{"code":"not_allowed"} 403`, "folders", `{"path":"New"}`)
				m.want("LC_ALL=C ls "+folder+" "+folder+"/ion | xargs", folder+": Board Family ion maria "+folder+"/ion: letter.txt")

				// Both can use what one of them makes in the shared folder.
				maria.answers("204", "folders", `{"path":"Family/Trip"}`)
				ion.answers("204", "folders", `{"path":"Family/Trip/Tickets"}`)
				ion.answers(`{"code":"name_taken"} 409`, "folders", `{"path":"Family/Trip"}`)
				m.want("cd "+folder+"/Family && stat -c '%U:%G %a' Trip Trip/Tickets", "maria:family 2770\nion:family 2770")
				// She isn't in the group board, so her own group must not get its rights.
				maria.answers("204", "folders", `{"path":"Board/Notes"}`)
				m.want("stat -c '%U:%G %a' "+folder+"/Board/Notes", "maria:maria 700")

				// A move into the shared folder. Between subvolumes, nothing changes.
				if folder == "/srv/btrfs" {
					maria.answers(`{"code":"other_disk"} 409`, "move", `{"from":"maria/plan.txt","to":"Family/plan.txt"}`)
					m.want("cd "+folder+" && cat maria/plan.txt && LC_ALL=C ls Family | xargs", "hers\nPhotos Settings Trip")
				} else {
					maria.answers("204", "move", `{"from":"maria/plan.txt","to":"Family/plan.txt"}`)
					maria.answers("204", "move", `{"from":"Family/plan.txt","to":"maria/plan.txt"}`)
				}
				ion.answers("204", "move", `{"from":"ion/letter.txt","to":"ion/old.txt"}`)
			})
		}

		// What was answered is there, also when the power goes right after the last answer.
		m.powerCut()
		m.run("mountpoint -q /srv/btrfs || mount /dev/disk/by-id/virtio-extra0 /srv/btrfs")
		for _, folder := range []string{"/srv/ext4", "/srv/btrfs"} {
			m.want("cd "+folder+" && cat maria/plan.txt ion/old.txt && ls ion && stat -c '%U:%G %a' Family/Trip Family/Trip/Tickets Board/Notes",
				"hers\nhis\nold.txt\nmaria:family 2770\nion:family 2770\nmaria:maria 700")
		}
	})
}
