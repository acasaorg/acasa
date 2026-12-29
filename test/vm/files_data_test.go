package vm

import (
	"encoding/json"
	"strings"
	"testing"
)

// asks sends a request and reads the JSON of its answer into out.
func (w worker) asks(out any, request string, body ...string) {
	w.m.t.Helper()
	command := "curl -sS --fail-with-body --max-time 60 --unix-socket " + w.socket + " " + quote("http://worker/files/"+request)
	if len(body) > 0 {
		command += " --data " + quote(body[0])
	}
	must(w.m.t, json.Unmarshal([]byte(w.m.run(command)), out))
}

// TestFileData has two people with a shared folder that is a subvolume of its
// own. What they delete, copy and upload must survive the other one, a killed
// worker, a power cut and a full disk.
func TestFileData(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := boot(t, system, 2<<30)
		m.put("../../bin/acasa-filed", "/usr/local/bin/acasa-filed")
		const top = "/srv/btrfs"
		mounted := "mountpoint -q " + top + " || mount /dev/disk/by-id/virtio-extra0 " + top
		m.run(`chmod 755 /usr/local/bin/acasa-filed
			command -v mkfs.btrfs >/dev/null || { apt-get update && apt-get install -y btrfs-progs; } >/dev/null 2>&1
			groupadd family
			useradd --uid 2001 --create-home maria; useradd --uid 2002 --create-home ion
			gpasswd --add maria family; gpasswd --add ion family
			mkdir -p ` + top + `; mkfs.btrfs --quiet /dev/disk/by-id/virtio-extra0
			` + mounted + `; cd ` + top + `; chmod 755 .
			btrfs subvolume create Family; chown root:family Family; chmod 2770 Family
			install -d -m 700 -o maria -g maria maria; install -d -m 700 -o ion -g ion ion
			sudo -u maria sh -c 'umask 002; echo hers > maria/plan.txt; echo ours > Family/note.txt; mkdir Family/Mixed; echo m > Family/Mixed/m'
			sudo -u ion sh -c 'mkdir -m 755 Family/Mixed/his; echo his > Family/Mixed/his/letter.txt'
			sudo -u maria sh -c 'head -c 400M /dev/urandom > maria/film'; sync`)
		maria, ion := startWorker(m, "maria", top), startWorker(m, "ion", top)

		// Without the folders that acasa-hostd makes, nothing happens.
		maria.answers(`{"code":"not_set_up"} 409`, "trash", `{"path":"Family/note.txt"}`)
		maria.answers(`{"code":"not_set_up"} 409`, "transfer", `{"from":"maria/plan.txt","to":"Family/plan.txt"}`)
		m.want("cd "+top+" && cat Family/note.txt maria/plan.txt", "ours\nhers")
		m.run("cd " + top + ` && for place in . Family; do for name in trash uploads; do
			install -d -m 755 $place/.acasa-$name
			install -d -m 700 -o maria -g maria $place/.acasa-$name/2001
			install -d -m 700 -o ion -g ion $place/.acasa-$name/2002
			chmod g-s $place/.acasa-$name $place/.acasa-$name/200?; done; done; sync`)

		// The same folder a second time: a search ends, and an upload can be moved there.
		m.run("cd " + top + " && install -d -o ion -g ion ion/Again && mount --bind ion ion/Again && install -m 600 -o ion -g ion /dev/null ion/once")
		var found struct{ Results []struct{ Path string } }
		if ion.asks(&found, "search?path=&q=once"); len(found.Results) != 1 {
			t.Errorf("found %+v", found.Results)
		}
		ion.answers("204", "transfer", `{"from":"Family/note.txt","to":"ion/copy.txt"}`)
		m.run("curl -sS --fail-with-body --unix-socket " + ion.socket + " -H 'Tus-Resumable: 1.0.0' -H 'Upload-Length: 4' -H 'Upload-Metadata: path " +
			"aW9uL0FnYWluL25ldw==' -H 'Content-Type: application/offset+octet-stream' --data new. http://worker/files/upload")
		m.want("cat "+top+"/ion/new", "new.")
		m.run("umount " + top + "/ion/Again")

		// The trash belongs to one person, also in a shared folder.
		type item struct {
			ID       string `json:"id"`
			Deleting bool   `json:"deleting"`
		}
		var note, mixed item
		maria.asks(&note, "trash", `{"path":"Family/note.txt"}`)
		ion.answers(`{"items":[],"more":false} 200`, "trash?path=Family")
		ion.answers(`{"code":"not_found"} 404`, "trash/restore", `{"subvolume":"Family","id":"`+note.ID+`"}`)
		if out, err := m.try("sudo -u ion ls " + top + "/Family/.acasa-trash/2001"); err == nil {
			t.Errorf("ion sees the trash of maria: %s", out)
		}
		maria.answers("204", "trash/restore", `{"subvolume":"Family","id":"`+note.ID+`"}`)
		m.want("cat "+top+"/Family/note.txt", "ours")

		// She can't delete what is his. The rest comes back when she asks for it.
		maria.asks(&mixed, "trash", `{"path":"Family/Mixed"}`)
		one := `{"subvolume":"Family","id":"` + mixed.ID + `"`
		maria.answers(`{"code":"not_allowed"} 403`, "trash/delete", one+`}`)
		var list struct{ Items []item }
		if maria.asks(&list, "trash?path=Family"); len(list.Items) != 1 || !list.Items[0].Deleting {
			t.Errorf("the trash holds %+v", list.Items)
		}
		maria.answers(`{"code":"partly_deleted"} 409`, "trash/restore", one+`}`)
		maria.answers("204", "trash/restore", one+`,"rest":true}`)
		m.want("cat "+top+"/Family/Mixed/his/letter.txt", "his")

		// A move to the other subvolume takes the group and the rights of its new folder.
		maria.answers("204", "transfer", `{"from":"maria/plan.txt","to":"Family/plan.txt","delete_source":true}`)
		m.want("cd "+top+" && cat Family/plan.txt && stat -c '%U:%G %a' Family/plan.txt && ls maria", "hers\nmaria:family 660\nfilm")

		// Cut off in the middle: the source is whole, and the next worker removes the half copy.
		was := m.run("cd " + top + " && sha256sum maria/film")
		half := top + "/Family/.acasa-uploads/2001"
		cutOff := func(how func()) {
			t.Helper()
			m.run(`(curl -sS --unix-socket ` + maria.socket + ` http://worker/files/transfer \
				--data '{"from":"maria/film","to":"Family/film","delete_source":true}' >/dev/null 2>&1 &)
				for i in $(seq 1000); do
					[ "$(du -cm ` + half + `/*.copy 2>/dev/null | tail -1 | cut -f1)" -ge 50 ] && exit 0; sleep 0.01
				done; echo "the copy never came to its middle"; exit 1`)
			how()
			m.run(mounted)
			m.want("cd "+top+" && sha256sum maria/film && ls Family", was+"\nMixed\nnote.txt\nplan.txt")
			maria = startWorker(m, "maria", top)
			m.want("for i in $(seq 100); do [ -z \"$(ls "+half+" "+top+"/.acasa-uploads/2001 | grep copy)\" ] && break; sleep 0.1; done; find "+
				half+" "+top+"/.acasa-uploads/2001 -type f", "")
		}
		cutOff(func() { m.run("ls " + half + "/*.copy && pkill -9 -u maria acasa-filed; sleep 1") })
		cutOff(m.powerCut)
		maria.answers("204", "transfer", `{"from":"maria/film","to":"Family/film","delete_source":true}`)
		m.powerCut()
		m.run(mounted)
		m.want("cd "+top+" && sha256sum < Family/film && ls maria", strings.Fields(was)[0]+"  -")

		// On a full disk an upload is refused, and deleting for good still works.
		maria = startWorker(m, "maria", top)
		var film item
		maria.asks(&film, "trash", `{"path":"Family/film"}`)
		m.run("cd " + top + "/Family && sudo -u ion sh -c 'cat /dev/zero > fill' 2>/dev/null || true; sync")
		m.want("curl -sS --unix-socket "+maria.socket+" -H 'Tus-Resumable: 1.0.0' -H 'Upload-Length: 100000000' -H 'Upload-Metadata: path "+
			"RmFtaWx5L25ldw==' -X POST http://worker/files/upload", `{"code":"disk_full"}`)
		t.Logf("the trash on a full disk: %s", m.run("curl -sS -w ' %{http_code}' --unix-socket "+maria.socket+
			` http://worker/files/trash --data '{"path":"Family/plan.txt"}'`))
		maria.answers("204", "trash/delete", `{"subvolume":"Family","id":"`+film.ID+`"}`)
		m.want("ls "+top+"/Family/.acasa-trash/2001 | grep -c "+film.ID+" || true", "0")
	})
}
