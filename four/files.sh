#!/usr/bin/env bash
# Spike 4, files. Makes users and formats a disk image, so it runs only on a throwaway GitHub machine.
set -uo pipefail
[ "${GITHUB_ACTIONS:-}" = true ] && [ "$(id -u)" = 0 ] || { echo "only as root on a GitHub machine"; exit 1; }
cd "$(dirname "$0")" || exit 1
wrong=0
is() { if [ "$2" = "$3" ]; then echo "ok    $1: $2"; else echo "WRONG $1: got '$2', want '$3'"; wrong=1; fi; }
b64() { printf %s "$1" | base64 -w0; }

CGO_ENABLED=0 go build -o /usr/local/bin/filed ./filed && CGO_ENABLED=0 go build -o /usr/local/bin/proxy ./proxy || exit 1
truncate -s 1536M /tmp/files.img && mkfs.btrfs -q /tmp/files.img && mkdir -p /srv/files && mount -o loop /tmp/files.img /srv/files || exit 1
useradd -r acasa
groupadd family
for p in maria ion; do
  useradd -M -s /usr/sbin/nologin -G family $p
  btrfs -q subvolume create /srv/files/$p
  chown $p:$p /srv/files/$p && chmod 700 /srv/files/$p
done
btrfs -q subvolume create /srv/files/shared
chown root:family /srv/files/shared && chmod 2770 /srv/files/shared
echo secret >/srv/files/ion/private.txt && chown ion:ion /srv/files/ion/private.txt && chmod 600 /srv/files/ion/private.txt
chmod 755 /srv/files

cat >/etc/systemd/system/acasa-filed@.socket <<'E'
[Socket]
ListenStream=/run/acasa-filed/%i.sock
SocketGroup=acasa
SocketMode=0660
E
cat >/etc/systemd/system/acasa-filed@.service <<'E'
[Service]
User=%i
ExecStart=/usr/local/bin/filed /srv/files %i
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/srv/files
PrivateTmp=yes
E
systemctl daemon-reload
systemctl start acasa-filed@maria.socket acasa-filed@ion.socket || exit 1
sudo -u acasa /usr/local/bin/proxy &
trap 'kill %1' EXIT
sleep 1

api=http://127.0.0.1:8080/api/v1
as() { local p=$1; shift; curl -s -H "X-Test-Person: $p" -H 'Tus-Resumable: 1.0.0' "$@"; }
# create <person> <folder> <name> <size>: prints "status id"
create() {
  as "$1" -o /dev/null -D /tmp/h -X POST "$api/upload/" -H "Upload-Length: $4" -H "Upload-Metadata: folder $(b64 "$2"),filename $(b64 "$3")" -w '%{http_code} '
  sed -n 's/^[Ll]ocation: .*\///p' /tmp/h | tr -d '\r'
}
part() { # person id offset file
  as "$1" -o /tmp/answer -w '%{http_code}' -X PATCH "$api/upload/$2" -H "Upload-Offset: $3" -H 'Content-Type: application/offset+octet-stream' --data-binary "@$4"
}

echo "== who runs"
is "worker before the first request" "$(systemctl is-active acasa-filed@maria.service)" inactive
is "a missing file" "$(as maria -o /dev/null -w '%{http_code}' $api/files/maria/none)" 404
is "worker's user" "$(ps -o user= -C filed)" maria
is "maria can't talk to ion's worker" "$(sudo -u maria curl -s -o /dev/null -w '%{http_code}' --unix-socket /run/acasa-filed/ion.sock http://x/files/ion/private.txt)" 000

echo "== an upload in two parts, with a cut in between"
head -c 100M /dev/urandom >/tmp/big && head -c 60M /tmp/big >/tmp/one && tail -c 40M /tmp/big >/tmp/two
chmod 644 /tmp/big /tmp/one /tmp/two
read -r code id < <(create maria maria film.bin 104857600)
is "create" "$code" 201
is "first part" "$(part maria "$id" 0 /tmp/one)" 204
systemctl stop acasa-filed@maria.service
is "asks where to continue, after a restart" "$(as maria -I "$api/upload/$id" | tr -d '\r' | sed -n 's/^[Uu]pload-[Oo]ffset: //p')" 62914560
staged=$(stat -c '%d:%i' /srv/files/maria/.acasa-uploads-$(id -u maria)/"$id".part)
is "second part" "$(part maria "$id" 62914560 /tmp/two)" 204
is "same file, moved and not copied" "$(stat -c '%d:%i' /srv/files/maria/film.bin)" "$staged"
is "owner" "$(stat -c %U:%G /srv/files/maria/film.bin)" maria:maria
cmp /tmp/big /srv/files/maria/film.bin && echo "ok    content"

echo "== download"
is "a part of the file" "$(as maria -r 1000000-1000099 -o /tmp/r -w '%{http_code} %{size_download}' $api/files/maria/film.bin)" "206 100"
cmp <(tail -c +1000001 /tmp/big | head -c 100) /tmp/r && echo "ok    the right part"
is "ion's private file, for maria" "$(as maria -o /dev/null -w '%{http_code}' $api/files/ion/private.txt)" 403
is "ion's private file, for ion" "$(as ion -o /dev/null -w '%{http_code}' $api/files/ion/private.txt)" 200

echo "== a name that exists"
echo old >/srv/files/maria/a.txt && chown maria /srv/files/maria/a.txt
echo new >/tmp/new
read -r code id < <(create maria maria a.txt 4)
is "finish" "$(part maria "$id" 0 /tmp/new)" 409
is "the old file" "$(cat /srv/files/maria/a.txt)" old
is "keep both" "$(as maria -o /dev/null -w '%{http_code}' -X POST "$api/finish/$id?name=a%20(2).txt")" 200
is "the new file" "$(cat '/srv/files/maria/a (2).txt')" new
for i in $(seq 20); do create maria maria race.txt 4; done | cut -d' ' -f2 >/tmp/ids
while read -r id; do part maria "$id" 0 /tmp/new >/tmp/race."$id" & jobs+=($!); done </tmp/ids
wait "${jobs[@]}"
is "twenty uploads to one name at the same time, winners" "$(cat /tmp/race.* | grep -o 204 | wc -l)" 1

echo "== another subvolume"
read -r code id < <(create maria shared x.txt 4)
is "staged there" "$(ls /srv/files/shared/.acasa-uploads-$(id -u maria)/"$id".part 2>&1)" "/srv/files/shared/.acasa-uploads-$(id -u maria)/$id.part"
is "finish" "$(part maria "$id" 0 /tmp/new)" 204
is "owner and group" "$(stat -c %U:%G /srv/files/shared/x.txt)" maria:family
read -r code id < <(create ion shared y.txt 4)
is "ion uploads to the same shared folder, after maria" "$code $(part ion "$id" 0 /tmp/new)" "201 204"

echo "== leading outside"
ln -s /etc /srv/files/maria/etc; ln -s ../../../etc/passwd /srv/files/maria/p; ln -s ../ion /srv/files/maria/other
is "a link to /etc" "$(as maria -o /dev/null -w '%{http_code}' $api/files/maria/etc/passwd)" 400
is "a relative link" "$(as maria -o /dev/null -w '%{http_code}' $api/files/maria/p)" 400
is "dots" "$(as maria -o /dev/null -w '%{http_code}' --path-as-is "$api/files/..%2f..%2fetc%2fpasswd")" 307
is "a link to ion's folder" "$(as maria -o /dev/null -w '%{http_code}' $api/files/maria/other/private.txt)" 403
is "upload through a link" "$(create maria maria/etc x 1 | cut -d' ' -f1)" 400
is "upload to ../" "$(create maria ../../tmp x 1 | cut -d' ' -f1)" 400
is "a name with a slash" "$(create maria maria ../x 1 | cut -d' ' -f1)" 400

echo "== access taken away"
echo hi >/srv/files/shared/z.txt; chgrp family /srv/files/shared/z.txt; chmod 640 /srv/files/shared/z.txt
is "ion reads the shared file" "$(as ion -o /dev/null -w '%{http_code}' $api/files/shared/z.txt)" 200
gpasswd -d ion family >/dev/null
echo "note  after leaving the group, the running worker answers: $(as ion -o /dev/null -w '%{http_code}' $api/files/shared/z.txt)"
systemctl stop acasa-filed@ion.service
is "after the worker is stopped" "$(as ion -o /dev/null -w '%{http_code}' $api/files/shared/z.txt)" 403

echo "== a full disk"
head -c 1700M /dev/zero | tr '\0' x >/tmp/huge
read -r code id < <(create maria maria huge.bin "$(stat -c %s /tmp/huge)")
echo "note  answer: $(as maria -o /tmp/answer -w '%{http_code}' -X PATCH -T /tmp/huge -H 'Expect:' -H 'Upload-Offset: 0' -H 'Content-Type: application/offset+octet-stream' "$api/upload/$id") $(head -c 200 /tmp/answer)"
df -h --output=used,avail /srv/files | tail -1
echo "note  staged: $(stat -c %s /srv/files/maria/.acasa-uploads-"$(id -u maria)"/"$id".part), known offset: $(as maria -I "$api/upload/$id" | tr -d '\r' | sed -n 's/^[Uu]pload-[Oo]ffset: //p')"
rm /srv/files/maria/film.bin
is "nothing in place" "$(ls /srv/files/maria/huge.bin 2>/dev/null)" ""
is "another file" "$(cat /srv/files/maria/a.txt)" old
journalctl -u 'acasa-filed@*' --no-pager -o cat | grep -iE 'panic|fatal' | head
exit $wrong
