#!/bin/bash
# Builds swaplive, starts one container with systemd, runs the named scenarios in it and removes it.
# Never run it against a real server.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
name=${LAB_NAME:-swaplive-lab}
arch=$(docker version --format '{{.Server.Arch}}')
work=$(mktemp -d /tmp/umpty-swaplive-run.XXXXXX)
trap 'docker rm -f "$name" > /dev/null 2>&1 || true; rm -rf "$work"' EXIT

(cd "$root" && GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -o "$work/swaplive" ./cmd/swaplive)
docker image inspect swaplive-lab:go > /dev/null 2>&1 || docker build -q -t swaplive-lab:go "$here" > /dev/null
docker run -d --name "$name" --cpus 1 --memory 2g --pids-limit 2048 --privileged --cgroupns=private \
  --tmpfs /run --tmpfs /run/lock --tmpfs /tmp swaplive-lab:go > /dev/null
for _ in $(seq 1 30); do docker exec "$name" systemctl is-system-running 2> /dev/null | grep -qE 'running|degraded' && break; sleep 1; done
docker cp "$work/swaplive" "$name:/root/swaplive"
docker cp "$here/app" "$name:/root/app"
docker cp "$here/load.py" "$name:/root/load.py"
docker cp "$here/cut.py" "$name:/root/cut.py"
docker cp "$here/tiny" "$name:/root/tiny"
docker cp "$here/scenarios.sh" "$name:/root/scenarios.sh"
docker exec "$name" chown -R root:root /root/app /root/tiny /root/load.py /root/cut.py /root/scenarios.sh
docker exec "$name" ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519
first=()
while [ $# -gt 0 ] && [ "$1" != RESTART ]; do first+=("$1"); shift; done
status=0
docker exec "$name" bash /root/scenarios.sh "${first[@]}" || status=1
if [ $# -gt 0 ]; then
  shift
  docker restart -t 20 "$name" > /dev/null
  for _ in $(seq 1 40); do docker exec "$name" systemctl is-system-running 2> /dev/null | grep -qE 'running|degraded' && break; sleep 1; done
  docker exec -e NOSETUP=1 "$name" bash /root/scenarios.sh "$@" || status=1
fi
exit $status
