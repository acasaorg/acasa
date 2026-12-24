package vm

import (
	"os"
	"path/filepath"
	"testing"
)

// TestMachine checks the other tests: a power cut must really lose something,
// or every scenario with one would prove nothing.
func TestMachine(t *testing.T) {
	onEachSystem(t, func(t *testing.T, system string) {
		m := boot(t, system, 1<<30, 2<<30)
		m.want(`. /etc/os-release; echo "$ID-$VERSION_ID"`, system)
		m.want("lsblk --noheadings --nodeps --output SERIAL,SIZE | grep extra | tr -s ' ' | sort", "extra0 1G\nextra1 2G")
		if size := m.run("df --output=size --block-size=1G / | tail -1 | tr -d ' '"); size < "10" || len(size) != 2 {
			t.Errorf("the system has only %s GB", size)
		}

		file := filepath.Join(t.TempDir(), "hello")
		must(t, os.WriteFile(file, []byte("it's here"), 0o600))
		m.put(file, "/root/hello")
		m.restart()
		m.want("cat /root/hello", "it's here")

		m.run("echo safe > /root/safe; sync /root/safe /root; echo lost > /root/lost")
		m.powerCut()
		m.want("cat /root/safe; cat /root/lost 2>/dev/null || true", "safe")

		if _, err := m.try("false"); err == nil {
			t.Error("a script that fails looks like one that works")
		}
	})
}
