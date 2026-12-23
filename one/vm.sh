#!/usr/bin/env bash
# Runs only on a throwaway GitHub machine: starts containers and installs a program.
set -uo pipefail
[ "${GITHUB_ACTIONS:-}" = true ] || { echo "only on a GitHub machine"; exit 1; }
cd "$(dirname "$0")" || exit 1
uname -m
bash cases.sh || exit 1

case $(uname -m) in x86_64) arch=x86_64 ;; *) arch=aarch64 ;; esac
base=https://github.com/docker/compose/releases/download/v5.8.1/docker-compose-linux-$arch
curl -fsSLO "$base" && curl -fsSLO "$base.sha256" && sha256sum -c "docker-compose-linux-$arch.sha256" || exit 1
mv "docker-compose-linux-$arch" compose && chmod +x compose
clean() { env -i PATH=/usr/bin:/bin HOME=/nonexistent "$PWD/compose" --env-file /dev/null "$@"; }
clean version

echo "== the accepted file, run by Compose"
mkdir run && cp t/out-good.yaml run/compose.yaml
clean -p demo -f run/compose.yaml --progress json pull 2>pull.json
echo "exit $?, $(wc -l <pull.json) lines"
head -3 pull.json
grep -m2 '"current"' pull.json
tail -2 pull.json
clean -p demo -f run/compose.yaml --progress json up -d --wait 2>up.json
echo "exit $?"
cat up.json
seen=$(docker exec demo-web-1 cat /data/seen)
echo "seen: $seen"
# shellcheck disable=SC2016
[ "$seen" = 'costs $5|${EVIL:-/etc}|012' ] && echo "SAME" || echo "DIFFERENT"
docker inspect demo-web-1 --format '{{json .Config.Labels}}' | tr , '\n' | grep 'k\$'
clean -p demo -f run/compose.yaml down -v 2>&1 | tail -1

echo "== the same file as compose-go writes it, without doubling"
sed 's/\$\$/$/g' t/out-good.yaml >run/single.yaml
EVIL=taken-from-the-environment ./compose -p single -f run/single.yaml up -d 2>&1 | tail -1
sleep 2
docker inspect single-web-1 --format '{{json .Config.Env}}'
./compose -p single -f run/single.yaml down -v 2>&1 | tail -1

echo "== a provider starts a program on the host"
printf '#!/bin/sh\nid > /tmp/ran-on-host\necho "{\\"type\\":\\"info\\",\\"message\\":\\"hi\\"}"\n' >evil
chmod +x evil
sudo cp evil /usr/local/bin/evil
sudo env PATH=/usr/local/bin:/usr/bin:/bin "$PWD/compose" -p prov -f t/bad-provider.yaml up -d 2>&1 | tail -3
cat /tmp/ran-on-host

echo "== a .env file next to the file"
cp t/bad-novalue.yaml t/v.env run/
cp t/.env run/.env
env -i PATH=/usr/bin:/bin HOME=/nonexistent ./compose -p demo -f run/bad-novalue.yaml config | grep -E 'EVIL|PWD'
