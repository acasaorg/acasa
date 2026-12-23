#!/usr/bin/env bash
# Spike 2: update Immich, break it, and bring code and data back. usage: run.sh btrfs|ext4
# Formats a disk image, so it runs only on a throwaway GitHub machine.
set -uo pipefail
[ "${GITHUB_ACTIONS:-}" = true ] && [ "$(id -u)" = 0 ] || { echo "only as root on a GitHub machine"; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
fs=$1
data=/srv/acasa
app=$data/immich
TEST_LOGIN=$(openssl rand -hex 12)
export TEST_LOGIN RESTIC_REPOSITORY=$data/rollback RESTIC_PASSWORD=$TEST_LOGIN

say() { echo; echo "== $*"; }
die() { echo "FAILED: $*"; docker ps -a; docker logs --tail 40 immich-server-1 2>&1; docker logs --tail 40 immich-database-1 2>&1; exit 1; }
timed() { local t=$EPOCHREALTIME; "$@" || die "$*"; awk -v a="$t" -v b="$EPOCHREALTIME" -v n="$1 ${2:-} ${3:-}" 'BEGIN{printf "time: %.2f s  %s\n", b-a, n}'; }
used() { sync; df --output=used -BM $data | tail -1 | tr -d ' '; }
old() { VERSION=v3.4.3 POSTGRES=14-vectorchord0.4.3-pgvectors0.2.0 docker compose -p immich -f "$here/compose.yaml" "$@"; }
new() { VERSION=v4.0.1 POSTGRES=19-vectorchord1.5.0-upgrade docker compose -p immich -f "$here/compose.yaml" "$@"; }
healthy() { for _ in $(seq 120); do curl -fs http://127.0.0.1:2283/api/server/ping >/dev/null && return 0; sleep 1; done; return 1; }
# Every name, owner, right and content below a folder, as one number
print_of() { (cd "$1" && find . -printf '%p %U:%G %m %l\n' | sort; find . -type f -print0 | sort -z | xargs -0 sha256sum) | sha256sum | cut -c1-16; }

say "a $fs disk"
truncate -s 12G /tmp/disk.img
"mkfs.$fs" -q /tmp/disk.img || die mkfs
mkdir -p $data && mount -o loop /tmp/disk.img $data || die mount
if [ "$fs" = btrfs ]; then btrfs -q subvolume create $app; else mkdir $app; restic -q init; fi
mkdir -p $app/library $app/postgres
(cd "$here" && go build -o /tmp/door door.go) || die door
/tmp/door /tmp/closed 2>/dev/null &
trap 'kill %1' EXIT

say "the old version, with photos"
old pull -q || die pull
old up -d --quiet-pull 2>&1 | tail -1
healthy || die "the old version doesn't start"
python3 "$here/client.py" http://127.0.0.1:8080 fill /tmp/photos || die fill
sleep 20 # thumbnails
python3 "$here/client.py" http://127.0.0.1:8080 list | tee /tmp/before
curl -s http://127.0.0.1:2283/api/server/version; echo

say "1. pull while the old version runs"
timed new pull -q
curl -fs http://127.0.0.1:8080/api/server/ping || die "not reachable during the pull"
echo; echo "used: $(used)"

head -c 1G /dev/urandom >$app/library/video
if [ "$fs" = ext4 ]; then echo "a first copy while the old version still runs:"; timed restic -q backup $app; fi

say "2. close the door and stop"
touch /tmp/closed
timed old stop
old rm -f >/dev/null 2>&1
photos=$(print_of $app)

say "3. rollback point"
if [ "$fs" = btrfs ]; then
  timed btrfs subvolume snapshot -r $app $data/point
  touch $data/point/x 2>&1
else
  timed restic -q backup $app
fi
echo "used: $(used)"

say "4. the new version, behind the closed door"
timed new up -d --quiet-pull
timed healthy
curl -s http://127.0.0.1:2283/api/server/version; echo
echo "upload through the gateway during the check:"
python3 "$here/client.py" http://127.0.0.1:8080 upload "$(find /tmp/photos -type f | head -1)" && die "the door was open"
echo "seen directly by the health check:"
python3 "$here/client.py" http://127.0.0.1:2283 list | diff /tmp/before - && echo "the update kept everything"
echo "used: $(used)"

say "the old version on the new version's data, without a rollback"
new stop 2>/dev/null
new rm -f >/dev/null 2>&1
old up -d 2>&1 | tail -1
sleep 15
docker logs --tail 4 immich-database-1 2>&1
curl -fs -m 5 http://127.0.0.1:2283/api/server/ping && echo " it runs" || echo "it doesn't run"
old down >/dev/null 2>&1

say "break the new version on purpose"
find $app/library -name '*.jpg' -delete
head -c 1M /dev/urandom >"$(find $app/postgres -type f -size +1M | head -1)"
new up -d >/dev/null 2>&1
sleep 20
python3 "$here/client.py" http://127.0.0.1:2283 list | diff /tmp/before - >/dev/null && die "it isn't broken"
new stop >/dev/null 2>&1
new rm -f >/dev/null 2>&1

say "5. roll back"
mv $app $data/failed || die mv
if [ "$fs" = btrfs ]; then
  before=$(print_of $data/point)
  timed btrfs subvolume snapshot $data/point $app
else
  timed restic -q restore latest --target / --include $app
  timed restic -q check --read-data
fi
[ "$(print_of $app)" = "$photos" ] && echo "the data is exactly as before the update" || echo "DIFFERENT data"
timed old up -d
timed healthy
python3 "$here/client.py" http://127.0.0.1:2283 list | diff /tmp/before - || die "photos or albums are missing"
echo "every photo and album is back"
rm /tmp/closed
python3 "$here/client.py" http://127.0.0.1:8080 upload "$(find /tmp/photos -name silver_fir.jpg)" | cut -c1-8
curl -s http://127.0.0.1:8080/api/server/version; echo
if [ "$fs" = btrfs ]; then [ "$(print_of $data/point)" = "$before" ] && echo "the rollback point is unchanged" || echo "CHANGED rollback point"; fi
echo "used: $(used)"
old down >/dev/null 2>&1

say "with ten times more data"
mkdir -p $app/library/more
for i in $(seq 40); do head -c 50M /dev/urandom >$app/library/more/$i; done
sync
if [ "$fs" = btrfs ]; then timed btrfs subvolume snapshot -r $app $data/point2; else timed restic -q backup $app; timed restic -q backup $app; fi
echo "used: $(used)"
