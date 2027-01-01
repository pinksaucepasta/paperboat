#!/usr/bin/env bash
# CI end-to-end, 3 server instances (tools/ci/job.sh e2e-multi): the real server services (server/ee/e2e TestE2EServe,
# identity provider faked) on PostgreSQL, systemd containers each running a real `pb` that pairs, then the stages in
# E2E_STAGES (pair exec installpair multi; installpair = the curl one-liner in containers with and without systemd;
# multi = 3 server instances behind TestE2EProxy, one SIGKILLed). Any failing step fails
# the run. Every other core path is TestE2ECore (tools/ci/job.sh e2e).
#   PAPERBOAT_TEST_DATABASE_DSN  isolated *_test database (CI service container)
set -euo pipefail
cd "$(dirname "$0")/../../../.."
root=$PWD work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/e2e.XXXXXX") stages=${E2E_STAGES:-pair} pids=()
host=e2e-server.example.test
# Per run: ports and container names, so two runs on one host (or this and TestE2ECore) cannot collide.
# four distinct free ports in 20000-29999 (not the kernel's range: a firewall that admits containers to the host
# may not cover it), all held open together while they are chosen
read -r port p1 p2 p3 < <(python3 -c '
import random, socket
s = []
while len(s) < 4:
    x = socket.socket()
    try:
        x.bind(("0.0.0.0", random.randint(20000, 29999)))
        s.append(x)
    except OSError:
        x.close()
print(*[x.getsockname()[1] for x in s])')
id=$$
ctr() { echo "$1-$id"; } # a machine's container; the machine keeps its own name for pb
gateway=$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')
diagnose() { # on failure: what the server answered and what the daemons said
  echo "--- server last requests"; { grep -hE "request method|panic" "$work"/proxy.log "$work/server.log" | tail -60 | cut -c1-300; } || true
  echo "--- leader log"; grep -H "leader" "$work"/server?.log 2>&1 | cut -c1-260 | tail -30 || true
  echo "--- advisory locks"; psql "$PAPERBOAT_TEST_DATABASE_DSN" -c "select l.pid,l.granted,a.state,a.backend_start,now() from pg_locks l left join pg_stat_activity a using(pid) where l.locktype='advisory'" 2>&1 || true
  echo "--- machines"; psql "$PAPERBOAT_TEST_DATABASE_DSN" -c "select alias,state,online,seat_state,configured_capabilities,observed_capabilities,last_seen_at,now() from paperboat.user_machines" 2>&1 || true
  for c in e2e-a e2e-b e2e-c; do # full journal kept in $work before the EXIT trap removes the container
    docker exec "$(ctr $c)" journalctl --no-pager -u 'paperboat*' >"$work/$c.journal.log" 2>&1 || true
    echo "--- $c daemon (last 25 lines; full journal: $work/$c.journal.log)"; tail -n 25 "$work/$c.journal.log" | cut -c1-300
  done
}
trap 'rc=$?; [ $rc -eq 0 ] || diagnose; touch "$work/stop"; sleep 3; docker rm -f "$(ctr e2e-a)" "$(ctr e2e-b)" "$(ctr e2e-c)" "$(ctr e2e-ip1)" "$(ctr e2e-ip2)" "$(ctr e2e-ip3)" >/dev/null 2>&1 || true; kill $(jobs -p) 2>/dev/null || true' EXIT
step() { printf '\n== %s\n' "$*"; }
has() { [[ " $stages " == *" $1 "* ]]; }

step "certificates"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj "/CN=e2e-ca" -keyout "$work/ca.key" -out "$work/ca.pem" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -subj "/CN=$host" -keyout "$work/tls.key" -out "$work/tls.csr" 2>/dev/null
printf 'subjectAltName=DNS:%s\n' "$host" >"$work/san"
openssl x509 -req -in "$work/tls.csr" -CA "$work/ca.pem" -CAkey "$work/ca.key" -CAcreateserial -days 1 -extfile "$work/san" -out "$work/tls.pem" 2>/dev/null

step "build pb"
v=dev-e2e; p=github.com/pinksaucepasta/paperboat/cli/internal/buildinfo
(cd cli && CGO_ENABLED=0 go build -trimpath -ldflags "-X $p.Version=$v -X $p.Commit=$(git rev-parse HEAD) -X $p.ProtocolVersion=1 -X $p.DefaultServerURL=https://$host:$port -X $p.DefaultReleaseURL=https://$host:$port" -o "$work/pb" ./cmd/pb)

step "server"
(cd server && go test -c -o "$work/server.test" ./ee/e2e)
instance() { # n [extra env]: one server process; instance 1 seeds the account and writes tokens.json
  local n=$1; shift
  # exec: the background pid is the server process itself, so the SIGKILL below reaches it
  (cd server/ee/e2e && exec env PAPERBOAT_E2E_DIR=$work PAPERBOAT_E2E_URL=https://$host:$port "$@" \
    "$work/server.test" -test.v -test.timeout 30m -test.run '^TestE2EServe$' >"$work/server$n.log" 2>&1) &
  pids[$n]=$!
}
if has multi; then
  key=e2e:$(head -c32 /dev/urandom | base64 | tr '+/' '-_' | tr -d '=')
  multi=(PAPERBOAT_E2E_MINT_KEY=$key PAPERBOAT_E2E_INSTANCES=3)
  instance 1 "${multi[@]}" PAPERBOAT_E2E_INTERNAL=127.0.0.1:$p1
else
  instance 1 PAPERBOAT_E2E_LISTEN=0.0.0.0:$port PAPERBOAT_E2E_TLS_CERT=$work/tls.pem PAPERBOAT_E2E_TLS_KEY=$work/tls.key
fi
ln -s server1.log "$work/server.log"
for _ in $(seq 120); do [ -s "$work/tokens.json" ] && break; sleep 1; done
[ -s "$work/tokens.json" ] || { tail -30 "$work/server.log"; echo "server did not start" >&2; exit 1; }
if has multi; then
  for n in 2 3; do pn=p$n; instance $n "${multi[@]}" PAPERBOAT_E2E_FOLLOWER=1 PAPERBOAT_E2E_INTERNAL=127.0.0.1:${!pn}; done
  (cd server/ee/e2e && env PAPERBOAT_E2E_DIR=$work PAPERBOAT_E2E_BACKENDS=127.0.0.1:$p1,127.0.0.1:$p2,127.0.0.1:$p3 \
    PAPERBOAT_E2E_LISTEN=0.0.0.0:$port PAPERBOAT_E2E_TLS_CERT=$work/tls.pem PAPERBOAT_E2E_TLS_KEY=$work/tls.key \
    "$work/server.test" -test.v -test.run '^TestE2EProxy$' >"$work/proxy.log" 2>&1) &
fi

step "machines"
docker build -q -t e2e-machine -f server/ee/e2e/multi/machine.Dockerfile server/ee/e2e/multi >/dev/null # the image TestE2ECore builds too
machines=(a b); has multi && machines+=(c)
for name in "${machines[@]}"; do
  c=$(ctr e2e-$name)
  docker run -d --name $c --privileged --dns-option single-request --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock \
    --add-host "$host:$gateway" e2e-machine >/dev/null
  sleep 6
  docker cp "$work/ca.pem" $c:/usr/local/share/ca-certificates/e2e-ca.crt
  docker exec $c update-ca-certificates >/dev/null
  docker cp "$work/pb" $c:/home/pbt/pb
  docker exec $c bash -c 'chown pbt:pbt /home/pbt/pb; chmod 755 /home/pbt/pb'
  X="docker exec -u pbt -e HOME=/home/pbt -w /home/pbt $c"
  $X ./pb install >/dev/null
  python3 -c 'import json,sys;sys.stdout.write(json.load(open(sys.argv[1]))["e2e-"+sys.argv[2]])' "$work/tokens.json" $name |
    ${X/docker exec/docker exec -i} bash -c 'umask 077; cat >token'
  for try in 1 2 3 4 5 6; do
    out=$($X /usr/local/bin/pb pair --enrollment-token-file /home/pbt/token --name e2e-$name --json || true)
    grep -q '"ok": *true' <<<"$out" && break
    sleep 10
  done
  grep -q '"ok": *true' <<<"$out" || { echo "pair e2e-$name failed: $out" >&2; exit 1; }
  $X rm -f token
  echo "paired e2e-$name"
done
has pair && echo "stage pair: PASS"

pbx() { docker exec -u pbt -e HOME=/home/pbt -w /home/pbt "$(ctr "$1")" /usr/local/bin/pb "${@:2}"; }
if has exec; then
  step "exec"
  [ "$(pbx e2e-a exec e2e-b -- echo e2e-ok)" = e2e-ok ]
  echo "stage exec: PASS"
fi
if has installpair; then
  # The user's one-liner, `curl … | PB_TOKEN=… sh`: the real cli/tools/install.sh with a signed release of this build,
  # pointed at it as e2e/suites/golden/g33_real_user.py point_at does, in plain containers without systemd (root, and
  # an account without sudo: user mode) and in the systemd one. Each must pair and serve exec.
  step "installpair"
  rel=$work/release; mkdir -p "$rel"; cp "$work/pb" "$rel/pb-linux-amd64"
  printf '# paperboat-release 2099.01.01.1\n%s  pb-linux-amd64\n' "$(sha256sum "$rel/pb-linux-amd64" | cut -d' ' -f1)" >"$rel/SHA256SUMS"
  ssh-keygen -q -t ed25519 -N '' -C pbe2e -f "$work/release.key"
  ssh-keygen -q -Y sign -f "$work/release.key" -n paperboat-release "$rel/SHA256SUMS"
  signers="paperboat-release namespaces=\"paperboat-release\" $(cut -d' ' -f1,2 "$work/release.key.pub")"
  python3 server/ee/e2e/multi/point_installer.py cli/tools/install.sh "$rel/install.sh" "$signers"
  chmod -R a+rX "$rel"
  cell() { # name docker-run-args...: a fresh container with the test CA, the release at /release and the server's name
    local c; c=$(ctr "$1"); shift
    docker run -d --name "$c" --dns-option single-request --add-host "$host:$gateway" "$@" >/dev/null
    sleep 3
    docker exec "$c" mkdir -p /usr/local/share/ca-certificates # a plain image has it only once ca-certificates is installed
    docker cp "$work/ca.pem" "$c:/usr/local/share/ca-certificates/e2e-ca.crt"
    docker cp "$rel" "$c:/release"
  }
  installpair() { # name user home: the one-liner as user, then exec on the machine from e2e-a
    local name=$1 user=$2 home=$3 c; c=$(ctr "$1")
    docker exec "$c" update-ca-certificates >/dev/null
    python3 -c 'import json,sys;sys.stdout.write(json.load(open(sys.argv[1]))[sys.argv[2]])' "$work/tokens.json" "$name" |
      docker exec -i -u "$user" "$c" sh -c "umask 077; cat >$home/token"
    docker exec -u "$user" -e HOME="$home" -w "$home" "$c" bash -c \
      "set -o pipefail; curl -fsSL file:///release/install.sh | PB_TOKEN=\"\$(cat token)\" PB_NAME=$name sh; rc=\$?; rm -f token; exit \$rc" ||
      { echo "install and pair of $name failed" >&2; exit 1; }
    # e2e-a learns of the new machine on its next peer update: exec until it answers, bounded (60 s)
    local out=
    for _ in $(seq 30); do
      out=$(pbx e2e-a exec "$name" -- echo e2e-ok 2>&1) && [ "$out" = e2e-ok ] && break
      sleep 2
    done
    [ "$out" = e2e-ok ] || { echo "exec on $name failed: $out" >&2; exit 1; }
    echo "installed and paired $name"
  }
  plain() { docker exec "$(ctr "$1")" sh -c "apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl ca-certificates $2 >/dev/null"; }
  cell e2e-ip1 ubuntu:24.04 sleep infinity; plain e2e-ip1 "" # root: the installer installs OpenSSH for its signature check
  installpair e2e-ip1 root /root
  # no sudo in the image: user mode; without root the installer cannot add OpenSSH, so it is there beforehand
  cell e2e-ip2 ubuntu:24.04 sleep infinity; plain e2e-ip2 openssh-client; docker exec "$(ctr e2e-ip2)" useradd -m pbu
  installpair e2e-ip2 pbu /home/pbu
  cell e2e-ip3 --privileged --cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock e2e-machine
  for _ in $(seq 60); do # booted, so install.sh sees systemd (as TestE2ECore waits for it)
    docker exec "$(ctr e2e-ip3)" systemctl is-system-running 2>/dev/null | grep -qE '^(running|degraded)$' && break
    sleep 1
  done
  installpair e2e-ip3 pbt /home/pbt
  echo "stage installpair: PASS"
fi
if has multi; then
  step "multi"
  bound=${E2E_RECONNECT_BOUND:-30}
  : >"$work/exec.log"
  ( while [ ! -e "$work/execstop" ]; do
      t=$(date +%s); r=ok
      [ "$(timeout 25 docker exec -u pbt -e HOME=/home/pbt -w /home/pbt "$(ctr e2e-a)" /usr/local/bin/pb exec e2e-b -- echo e2e-ok 2>/dev/null)" = e2e-ok ] || r=fail
      echo "$t $(date +%s) $r" >>"$work/exec.log"; sleep 1
    done ) &
  loop=$!
  sleep 20
  victim=
  for n in 1 2 3; do grep -q "worker leader acquired" "$work/server$n.log" && victim=$n; done
  [ -n "$victim" ] || { echo "no instance holds worker leadership" >&2; exit 1; }
  [ "$(grep -l "worker leader acquired" "$work"/server?.log | wc -l)" = 1 ] || { echo "more than one leader" >&2; exit 1; }
  kill -9 "${pids[$victim]}"; killed=$(date +%s); echo "killed leader instance $victim at $killed"
  wait "${pids[$victim]}" || [ $? = 137 ] || { echo "instance $victim did not die of SIGKILL" >&2; exit 1; } # reaps it
  sleep 3
  out=$(pbx e2e-a machine revoke e2e-c --yes); echo "$out"
  mid=$(printf '%s' "$out" | grep -o 'machine_[0-9a-f-]\{36\}' | head -1)
  [ -n "$mid" ] || { echo "revoke did not name the machine" >&2; exit 1; }
  # The new leader's worker_machines may already have final-deleted the revoked row (service_06.go finalDeleteMachine):
  # gone or revoked both pass; a live, unrevoked row for that id or alias fails.
  live=$(psql -At "$PAPERBOAT_TEST_DATABASE_DSN" -c "select count(*) from paperboat.user_machines where (id='$mid' or alias='e2e-c') and revoked_at is null and deleted_at is null and state not in ('revoked','disconnected','deleted')")
  [ "$live" = 0 ] || { echo "revoke did not take effect" >&2; exit 1; }
  ! timeout 25 docker exec -u pbt -e HOME=/home/pbt -w /home/pbt "$(ctr e2e-a)" /usr/local/bin/pb exec e2e-c -- true >/dev/null 2>&1 || { echo "exec reached the revoked machine" >&2; exit 1; }
  echo "revoke took effect"
  sleep 40; touch "$work/execstop"; wait $loop
  python3 server/ee/e2e/multi/multi_check.py "$work" "$bound" "$killed" "$victim"
  echo "stage multi: PASS"
fi
