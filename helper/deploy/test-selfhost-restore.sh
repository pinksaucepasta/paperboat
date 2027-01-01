#!/bin/sh
# Back up a self-hosted Paperboat on one machine and bring it back on an empty one with another Linux (policy CI job; needs docker and go):
# the same rows, keys and settings, over SFTP, with the real server. The steps are helper/internal/database/machine_test.go. A restore
# over a database with data and one with a wrong recovery key must be refused. Beside that, a third machine goes back in time.
set -eu
cd "$(dirname "$0")/../.."
work=$(mktemp -d) id=pb-restore-$$
cleanup() { docker rm -fv "$id-old" "$id-new" "$id-back" "$id-sftp" >/dev/null 2>&1; docker network rm "$id" >/dev/null 2>&1
  docker run --rm -v "$work:/work" debian:13 find /work -mindepth 1 -delete; rmdir "$work"; } # root's files
trap cleanup EXIT
if [ -n "${BIN:-}" ]; then cp "$BIN/machine.test" "$BIN/paperboat-server" "$work/"; else
  (cd helper && CGO_ENABLED=0 go test -c -o "$work/machine.test" ./internal/database) & tests=$!
  (cd server && CGO_ENABLED=0 go build -o "$work/paperboat-server" ./cmd/paperboat-server)
  wait "$tests"
fi
docker network create "$id" >/dev/null
docker run -d --name "$id-sftp" --network "$id" --network-alias backups.example.test debian:13 sleep infinity >/dev/null
mkdir "$work/place"
docker exec -i "$id-sftp" sh -eu >/dev/null <<'SFTP'
apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openssh-server
useradd -m repo && mkdir -p /run/sshd && ssh-keygen -A && /usr/sbin/sshd
install -d -o repo -g repo -m 700 /home/repo/.ssh /home/repo/backups
ssh-keygen -q -t ed25519 -N '' -f /tmp/key && install -o repo -g repo -m 600 /tmp/key.pub /home/repo/.ssh/authorized_keys
SFTP
field() { cat > "$work/place/$1"; }
echo sftp | field TYPE; echo backups.example.test | field HOST; echo 22 | field PORT; echo repo | field USER; echo /home/repo/backups | field PATH
docker exec "$id-sftp" cat /tmp/key | field PRIVATE_KEY
docker exec "$id-sftp" sh -c 'cut -d" " -f1,2 /etc/ssh/ssh_host_ecdsa_key.pub' | field HOST_KEY
machine() { # NAME IMAGE STEP TEST
  docker run -d --name "$id-$1" --network "$id" -v "$work:/shared" "$2" sleep infinity >/dev/null
  # a container runs no systemd: pbh's daemon-reload has nothing to reload there
  docker exec "$id-$1" sh -c 'printf "#!/bin/sh\n" >/usr/local/bin/systemctl && chmod 755 /usr/local/bin/systemctl'
  docker exec "$id-$1" sh -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq ca-certificates' >/dev/null 2>&1
  docker exec -e PAPERBOAT_TEST_MACHINE="$3" "$id-$1" /shared/machine.test -test.v -test.run "^$4\$" > "$work/$1.log" 2>&1 || {
    grep -v ' INFO: ' "$work/$1.log" | tail -n 60
    docker exec "$id-$1" sh -c '[ ! -f /shared/got.sql ] || diff /shared/expected.sql /shared/got.sql | head -n 20' || true
    echo "test-selfhost-restore: FAIL ($4)" >&2; exit 1
  }
  grep -q -- "--- PASS: $4" "$work/$1.log" || { echo "test-selfhost-restore: FAIL: $4 did not run" >&2; exit 1; }
}
machine back debian:13 back TestMachineGoesBack & back=$!
machine old ubuntu:24.04 backup TestMachineBacksUp
docker stop -t 5 "$id-old" >/dev/null # the old machine is off
machine new debian:13 restore TestMachineRestores
wait "$back"
echo "test-selfhost-restore: PASS (backup on Ubuntu 24.04, restore onto an empty Debian 13: same rows, keys and settings; a machine goes back in time)"
