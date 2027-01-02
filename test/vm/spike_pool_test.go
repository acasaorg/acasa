package vm

import (
	"strings"
	"testing"
	"time"
)

// Throwaway, on a branch that is never merged. See docs/design/2027-01-02-seamless-storage.md.

const spikeLib = `
cat > /root/lib.sh <<'EOS'
set +e
P=/pool
dev() { readlink -f /dev/disk/by-id/virtio-extra$1; }
part() { readlink -f /dev/disk/by-id/virtio-extra$1-part1; }
# one partition that leaves the last 100 MB free
prep() { d=$(dev $1); s=$(( $(blockdev --getsz $d) - 204800 - 2048 )); printf "label: gpt\nstart=2048,size=$s\n" | sfdisk --quiet $d; udevadm settle; }
first() { prep $1; mkfs.btrfs -q -d single -m dup $(part $1); mkdir -p $P; mount $(part $1) $P; mkdir $P/apps $P/folders; btrfs -q subvolume create $P/apps/x; btrfs -q subvolume create $P/folders/y; }
# files of random bytes, and their checksums on the system disk
fill() { for i in $(seq 1 $1); do head -c 4M /dev/urandom > $P/folders/y/f$i; done; sync; ( cd $P; sha256sum folders/y/f* > /root/sums; ); sync; }
sums() { ( cd $P; sha256sum --quiet -c /root/sums ) && echo sums-ok; }
# writes, flushes, and only then reports on the system disk
cat > /root/writer.sh <<'W'
i=$(cat /root/writer.n 2>/dev/null || echo 0)
while :; do i=$((i+1)); f=/pool/apps/x/w$i; head -c $((RANDOM % 60000 + 1000)) /dev/urandom > $f && sync $f && sync -f $f && s=$(sha256sum $f | cut -d' ' -f1) && echo "$s  $f" >> /root/saved && echo $i > /root/writer.n && sync /root/saved /root/writer.n || { echo "write failed at $i" >> /root/writer.err; sleep 0.2; }; sleep 0.05; done
W
writer() { systemd-run -q --unit=writer$RANDOM bash /root/writer.sh; }
nowriter() { systemctl stop 'writer*' 2>/dev/null || true; }
saved() { grep -E '^[0-9a-f]{64}  /pool/' /root/saved > /root/saved.ok || true; sha256sum --quiet -c /root/saved.ok && echo "saved-ok $(wc -l < /root/saved.ok)"; }
kinds() { btrfs filesystem df $P | sed 's/, total.*//' | grep -v Global | tr '\n' ';'; }
gen() { btrfs inspect-internal dump-super $(part $1) | awk '/^generation/{print $2}'; }
pull() { d=$(basename $(dev $1)); pci=$(readlink -f /sys/block/$d/device/..); echo 1 > $pci/remove; udevadm settle; }
back() { echo 1 > /sys/bus/pci/rescan; udevadm settle; sleep 1; }
gone() { for i in $(seq 1 ${2:-120}); do btrfs balance status $P 2>&1 | grep -q 'No balance' && return 0; sleep 1; done; echo balance-still-runs; }
EOS
command -v btrfs >/dev/null || echo NO-BTRFS-PROGS; (apt-get -qq update && DEBIAN_FRONTEND=noninteractive apt-get -qq -y install btrfs-progs) >/root/apt.log 2>&1 || tail -5 /root/apt.log; echo; uname -r; btrfs --version | head -1`

func spike(t *testing.T, sizes []int64, scenario func(m *machine, say func(what, script string) string)) {
	onEachSystem(t, func(t *testing.T, system string) {
		for i := range sizes {
			sizes[i] = sizes[i] &^ 511
		}
		m := bootWithMemory(t, system, 640, sizes...)
		t.Log("SYSTEM ", system, strings.ReplaceAll(m.run(spikeLib), "\n", " "))
		scenario(m, func(what, script string) string {
			out, err := m.try(". /root/lib.sh; " + script)
			mark := ""
			if err != nil {
				mark = " [exit!=0]"
			}
			t.Logf("== %s%s\n%s", what, mark, out)
			return out
		})
	})
}

const gb = int64(1) << 30

// Grow under load, with ten power cuts in both directions.
func TestSpikeGrow(t *testing.T) {
	spike(t, []int64{4 * gb, 4 * gb}, func(m *machine, say func(string, string) string) {
		say("one disk", "first 0; fill 250; kinds; prep 1")
		say("writer", "writer; sleep 2; tail -1 /root/saved")
		say("add", "btrfs device add $(part 1) $P; kinds")
		up := true
		for i := range 10 {
			order := "btrfs balance start --bg -f -mconvert=raid1 -dconvert=raid1 $P"
			if !up {
				order = "btrfs balance start --bg -f -dconvert=single -mconvert=dup $P"
			}
			say("start", order)
			time.Sleep(time.Duration(150+i*i*25) * time.Millisecond)
			say("state before the cut", "btrfs balance status $P; kinds")
			m.powerCut()
			say("after the cut", "mount $(part 0) $P; btrfs balance status $P; kinds; gone x; echo; echo after: $(kinds); sums; saved; writer")
			up = !up
		}
		say("end", "nowriter; gone x; btrfs balance start -f -mconvert=raid1,soft -dconvert=raid1,soft $P; kinds; btrfs scrub start -B $P; sums; saved; cat /root/writer.err 2>/dev/null | tail -3; umount $P; btrfs check --readonly $(part 0) 2>&1 | tail -12")
	})
}

// A disk goes away while writing, the server starts without it, and it comes back.
func TestSpikeMissing(t *testing.T) {
	spike(t, []int64{4 * gb, 4 * gb, 4 * gb}, func(m *machine, say func(string, string) string) {
		say("protected", "first 0; fill 100; prep 1; btrfs device add $(part 1) $P; btrfs balance start -f -mconvert=raid1 -dconvert=raid1 $P; kinds; touch $P/apps/x/nocow; chattr +C $P/apps/x/nocow; yes OLD | head -c 40M > $P/apps/x/nocow; sync; echo; echo gen $(gen 0) $(gen 1)")
		say("pull while writing", "writer; sleep 2; pull 1; sleep 6; tail -1 /root/writer.n; cat /root/writer.err 2>/dev/null | tail -2; yes NEW | head -c 40M | dd of=$P/apps/x/nocow conv=notrunc,fsync status=none; saved; kinds; btrfs device stats $P | grep -v ' 0$'")
		m.powerCut()
		say("both disks are back: generations", "echo gen $(gen 0) $(gen 1); udevadm info -q property $(part 0) | grep -E 'SYSTEMD_READY|ID_BTRFS_READY'")
		say("mounted together as the system would", "mount $(part 0) $P; for i in 1 2 3 4 5 6; do echo 3 > /proc/sys/vm/drop_caches; (sleep 0.0$i; tr -d '\\n' < $P/apps/x/nocow | fold -w3 | sort | uniq -c | tr '\\n' ' ') ; done; sums; saved")
		say("scrub, and then the file without checksums", "btrfs scrub start -B $P 2>&1 | tail -8; for i in 1 2 3 4 5 6; do echo 3 > /proc/sys/vm/drop_caches; tr -d '\\n' < $P/apps/x/nocow | fold -w3 | sort | uniq -c | tr '\\n' ' '; done; sums; saved; umount $P")
		say("start without disk 1", "pull 1; btrfs device scan --forget; udevadm trigger -c add $(part 0); udevadm settle; udevadm info -q property $(part 0) | grep -E 'SYSTEMD_READY|ID_BTRFS_READY'; echo normal:; mount $(part 0) $P 2>&1 | head -2; echo ro,degraded:; mount -o ro,degraded $(part 0) $P && sums; umount $P")
		say("systemd unit by UUID", "u=$(blkid -s UUID -o value $(part 0)); printf \"[Mount]\\nWhat=/dev/disk/by-uuid/$u\\nWhere=/pool\\nType=btrfs\\nOptions=degraded\\n\" > /etc/systemd/system/pool.mount; systemctl daemon-reload; timeout 15 systemctl start pool.mount; echo exit $?; systemctl list-jobs --no-pager | head -4; systemctl cancel; rm /etc/systemd/system/pool.mount; systemctl daemon-reload")
		say("write without disk 1", "mount -o degraded $(part 0) $P; for i in $(seq 1 300); do head -c 4M /dev/urandom > $P/folders/y/d$i; done; sync; kinds; echo; umount $P; btrfs device scan --forget; echo second time:; mount -o degraded $(part 0) $P; kinds; umount $P; echo gen $(gen 0)")
		say("only the old disk", "back; echo gen $(gen 0) $(gen 1); pull 0; btrfs device scan --forget; mount -o degraded $(part 1) $P; ls $P/folders/y | grep -c d; echo FORK > $P/folders/y/fork; for i in $(seq 1 30); do echo $i > $P/apps/x/z$i; sync; done; umount $P; echo gen old disk $(gen 1)")
		say("both after a fork", "back; btrfs device scan --forget; btrfs device scan >/dev/null; echo gen $(gen 0) $(gen 1); mount $(part 0) $P 2>&1 | head -2; ls $P/folders/y | grep -cE 'd|fork'; sums 2>&1 | tail -2; dmesg | grep -i btrfs | tail -6; umount $P")
		say("repair as the design says", "btrfs device scan --forget; old=$(part 1); pull 1; btrfs device scan --forget; mount -o degraded $(part 0) $P && prep 2 && btrfs replace start -B 2 $(part 2) $P; btrfs replace status -1 $P; echo before soft: $(kinds); btrfs balance start -f -mconvert=raid1,soft -dconvert=raid1,soft $P; echo after: $(kinds); btrfs scrub start -B $P | tail -4; sums; saved; ls $P/folders/y | grep -c d")
	})
}

// Full disks that get one more.
func TestSpikeFull(t *testing.T) {
	spike(t, []int64{3 * gb, 3 * gb, 3 * gb}, func(_ *machine, say func(string, string) string) {
		full := "i=0; while head -c 16M /dev/urandom > $P/folders/y/b$i 2>/dev/null; do i=$((i+1)); done; while head -c 4K /dev/urandom > $P/apps/x/s$i 2>/dev/null; do i=$((i+1)); done; sync; df -h $P | tail -1; btrfs filesystem usage -b $P | grep -iE 'unallocated|/dev/' | tail -4; "
		usage := "kinds; btrfs filesystem usage $P | sed -n '/Unallocated/,$p'; "
		say("one full disk", "first 0; fill 20; "+full)
		say("second disk, metadata first", "prep 1; btrfs device add $(part 1) $P; btrfs balance start -f -mconvert=raid1 $P; echo meta exit $?; btrfs balance start -f -dconvert=raid1 $P; echo data exit $?; btrfs balance start -f -mconvert=raid1,soft -dconvert=raid1,soft $P; echo again exit $?; "+usage+"sums; echo x > $P/apps/x/after && sync; echo write exit $?")
		say("way out: first move some to the new disk", "btrfs balance start -ddevid=1,limit=3 $P; echo move exit $?; btrfs balance start -f -mconvert=raid1,soft $P; echo meta exit $?; btrfs balance start -f -dconvert=raid1,soft $P; echo data exit $?; "+usage+"sums")
		say("fill the pair", full+usage)
		say("a third disk", "prep 2; btrfs device add $(part 2) $P; head -c 1500M /dev/zero > $P/folders/y/more; sync; echo write exit $?; rm $P/folders/y/more; btrfs balance start --full-balance $P; echo balance exit $?; "+usage)
		say("way out: a few with one copy for a moment", "btrfs balance start -f -dconvert=single,limit=4 $P; echo single exit $?; btrfs balance start -f -dconvert=raid1,soft $P; echo back exit $?; btrfs balance start --full-balance $P; echo balance exit $?; "+usage+"sums")
	})
}

// The same with a little room that the file system doesn't know about.
func TestSpikeReserve(t *testing.T) {
	spike(t, []int64{4 * gb, 4 * gb, 4 * gb}, func(_ *machine, say func(string, string) string) {
		full := "i=0; while head -c 16M /dev/urandom > $P/folders/y/b$i 2>/dev/null; do i=$((i+1)); done; while head -c 4K /dev/urandom > $P/apps/x/s$i 2>/dev/null; do i=$((i+1)); done; sync; df -h $P | tail -1; "
		usage := "kinds; btrfs filesystem usage $P | sed -n '/Unallocated/,$p'; "
		say("one full disk with a reserve", "first 0; btrfs filesystem resize 1:-900M $P; fill 20; "+full+usage)
		say("second disk", "prep 1; btrfs device add $(part 1) $P; btrfs filesystem resize 1:max $P; btrfs balance start -f -mconvert=raid1 $P; echo meta exit $?; btrfs balance start -f -dconvert=raid1 $P; echo data exit $?; btrfs filesystem resize 1:-900M $P; btrfs filesystem resize 2:-900M $P; "+usage+"sums")
		say("fill the pair", full+usage)
		say("third disk", "prep 2; btrfs device add $(part 2) $P; btrfs filesystem resize 1:max $P; btrfs filesystem resize 2:max $P; btrfs balance start --full-balance $P; echo balance exit $?; btrfs filesystem resize 1:-900M $P; btrfs filesystem resize 2:-900M $P; btrfs filesystem resize 3:-900M $P; "+usage+"sums; head -c 700M /dev/zero > $P/folders/y/more; echo write exit $?")
	})
}

// Replacing a single disk of which a part is damaged.
func TestSpikeReplace(t *testing.T) {
	spike(t, []int64{3 * gb, 3*gb - 40<<20, 2 * gb, 3 * gb, 5 * gb}, func(_ *machine, say func(string, string) string) {
		say("damage one file", "first 0; fill 20; yes MARKERSEVEN | head -c 4M > $P/folders/y/f7; sync; (cd $P; sha256sum folders/y/f* > /root/sums); umount $P; p=$(grep -aobm1 MARKERSEVEN $(part 0) | head -1 | cut -d: -f1); echo at $p; head -c 64K /dev/urandom | dd of=$(part 0) bs=4096 seek=$((p/4096+8)) conv=notrunc,fsync status=none; mount $(part 0) $P; cat $P/folders/y/f7 > /dev/null; echo read exit $?")
		say("replace onto a slightly smaller disk", "prep 1; echo sizes $(blockdev --getsize64 $(part 0)) $(blockdev --getsize64 $(part 1)); btrfs replace start -B 1 $(part 1) $P; echo exit $?")
		say("replace onto a larger one", "prep 4; btrfs replace start -B 1 $(part 4) $P; echo exit $?; btrfs replace status -1 $P; btrfs device stats $P | grep -v ' 0$'; df -h $P | tail -1; btrfs filesystem resize 1:max $P; df -h $P | tail -1; sums 2>&1 | tail -3; dmesg | grep -i 'btrfs.*\\(unable\\|error\\)' | tail -3")
		say("locked empty folder", "umount $P; chattr +i $P; touch $P/x 2>&1; mount $(part 4) $P && ls $P; umount $P; touch $P/x 2>&1; mkdir $P/apps 2>&1; true")
	})
}

// Three sizes give the space that was promised.
func TestSpikeSpace(t *testing.T) {
	spike(t, []int64{4 * gb, 6 * gb, 8 * gb}, func(_ *machine, say func(string, string) string) {
		count := "sync; n=$(stat -c %s $P/folders/y/zeros); echo wrote $((n/1048576)) MB; rm $P/folders/y/zeros; sync; "
		say("protected", "first 0; prep 1; prep 2; btrfs device add $(part 1) $(part 2) $P; btrfs balance start -f -mconvert=raid1 -dconvert=raid1 $P; a=$(($(blockdev --getsz $(part 0))/2048)); b=$(($(blockdev --getsz $(part 1))/2048)); c=$(($(blockdev --getsz $(part 2))/2048)); echo disks $a $b $c promise $(( (a+b+c)/2 )) full $((a+b+c)); df -m $P | tail -1; dd if=/dev/zero of=$P/folders/y/zeros bs=1M status=none; "+count)
		say("full capacity", "btrfs balance start -dusage=0 -musage=0 $P; echo empty ones gone $?; btrfs balance start -f -dconvert=single $P; kinds; df -m $P | tail -1; dd if=/dev/zero of=$P/folders/y/zeros bs=1M status=none; "+count)
		say("and back", "sleep 2; btrfs balance start -dusage=0 -musage=0 $P; btrfs balance start -f -dconvert=raid1 $P; kinds; df -m $P | tail -1")
		say("take one out", "btrfs balance start -dusage=0 $P; btrfs device remove $(part 2) $P; echo exit $?; btrfs device remove $(part 1) $P; echo below two exit $?; btrfs balance start -f -dconvert=single -mconvert=dup $P; btrfs device remove $(part 1) $P; echo exit $?; kinds; btrfs filesystem show $P")
	})
}

// The way the design repairs: written without a disk, then the old one is erased and built up again.
func TestSpikeRepair(t *testing.T) {
	spike(t, []int64{4 * gb, 4 * gb}, func(m *machine, say func(string, string) string) {
		say("protected", "first 0; fill 100; prep 1; btrfs device add $(part 1) $P; btrfs balance start -f -mconvert=raid1 -dconvert=raid1 $P; umount $P")
		say("only reading changes nothing", "a=$(gen 0); pull 1; btrfs device scan --forget; mount -o ro,degraded $(part 0) $P; sums; umount $P; echo gen before $a after $(gen 0)")
		say("go on without it", "mount -o degraded $(part 0) $P; writer; for i in $(seq 1 250); do head -c 4M /dev/urandom > $P/folders/y/f2$i; done; sync; (cd $P; sha256sum folders/y/f* > /root/sums); kinds")
		say("the old disk is back while running", "back; btrfs filesystem show $P; btrfs replace start -B -f 2 $(part 1) $P; echo without forgetting exit $?; btrfs device scan --forget $(part 1); wipefs -aq $(part 1); btrfs replace start -B -f 2 $(part 1) $P; echo exit $?; kinds; btrfs balance start -f -mconvert=raid1,soft -dconvert=raid1,soft $P; echo soft exit $?; kinds; btrfs scrub start -B $P | tail -3; sums; saved")
		m.powerCut()
		say("now the other disk goes", "mount $(part 0) $P; sums; umount $P; pull 0; btrfs device scan --forget; mount -o ro,degraded $(part 1) $P; sums; saved; cat /root/writer.err 2>/dev/null | wc -l")
	})
}
