#!/usr/bin/env bash
# Spike 4, thumbnails. Compares our program with libvips on the same photos.
set -uo pipefail
cd "$(dirname "$0")" || exit 1
CGO_ENABLED=0 go build -o /tmp/thumb ./thumb || exit 1
CGO_ENABLED=0 go build -tags noasm -o /tmp/thumb-noasm ./thumb || exit 1
ls -l /tmp/thumb | awk '{print "size of the program:", $5}'
nproc; vips --version
mkdir -p /tmp/p && cd /tmp/p || exit 1
a=https://raw.githubusercontent.com/immich-app/test-assets/main/formats
curl -fsSo iphone.heic $a/heic/IMG_2682.heic
curl -fsSo camera.hif "$a/heic/10bit-HDR-Rec2020-HLG.hif"
curl -fsSo pixel.jpg "$a/jpg/8bit-HDR-P3-gainmap.jpg"
for f in iphone.heic camera.hif pixel.jpg; do vipsheader $f; done
run() { # name, command
  for n in 1 2 3; do /usr/bin/time -f "%e s %M KB" "${@:2}" 2>&1 | tail -1; done | sort -t' ' -k1 | sed "s/^/$1 | /" | tail -2 | head -1
}
for f in iphone.heic camera.hif pixel.jpg; do
  echo "== $f"
  run "ours" /tmp/thumb $f out-$f
  run "ours, one processor" taskset -c 0 /tmp/thumb $f out1-$f
  run "ours, without assembly" /tmp/thumb-noasm $f out2-$f
  /tmp/thumb $f out-$f
  case $f in *.jpg) ;; *) run "ours, preview inside" /tmp/thumb $f prev-$f preview ;; esac
  run "libvips" vipsthumbnail $f --size 512x512 -o '/tmp/p/v-%s.webp[Q=80]'
  run "libvips, one processor" taskset -c 0 vipsthumbnail $f --size 512x512 -o '/tmp/p/v-%s.webp[Q=80]'
done
