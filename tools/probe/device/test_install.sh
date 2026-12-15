#!/bin/sh
# install.sh against a fake docker and a fake canary-setup.sh, in a scratch /etc and /var/lib: the files it writes, the machines it makes
# once (a second run keeps them), and what it refuses.
set -eu
here=$(cd "$(dirname "$0")" && pwd); w=$(mktemp -d); trap 'rm -rf "$w"' EXIT
mkdir -p "$w/cfg/browser-canary" "$w/etc" "$w/var"
printf '{"vantage":"device"}\n' >"$w/cfg/status.json"; echo statuskey >"$w/cfg/status.key"; echo me@example.test >"$w/cfg/browser-canary/email"; echo pw >"$w/cfg/browser-canary/password"
printf '#!/bin/sh\n' >"$w/pb"; chmod +x "$w/pb"
cat >"$w/cfg/device.env" <<ENV
CANARY_SERVER=https://api.example.test
PB=$w/pb
TOKEN_CMD='echo token'
CANARY_ENV_NAME=PROBE_ENV
CANARY_ENV_VALUE=fixture
ACCOUNT_ORIGIN=https://console.example.test
BROWSER_CANARY_CONSOLE=https://console.example.test
ENV
cat >"$w/docker" <<'F'
#!/bin/sh
echo "$*" >>"$W/docker.log"
case "$1" in
  info) exit 0;;
  compose) exit 0;;
  inspect) grep -qx "$2" "$W/made" 2>/dev/null; exit $?;;   # a container exists once the fake setup made it
  network) [ "$2" = inspect ] && exit 1; exit 0;;            # network.sh: no pb-probe yet, then created
  exec) echo "ssh-ed25519 AAAAhostkey root@$2";;             # the machine's ssh host key
esac
F
cat >"$w/setup" <<'F'
#!/bin/sh
# canary-setup.sh <host> <container> <name> <pb> [origin]
echo "$2 name=$3 token=${TOKEN_CMD:-} server=$CANARY_SERVER key=$CANARY_PROBE_KEY args=$CANARY_DOCKER_ARGS ${5:-}" >>"$W/setup.log"
echo "$2" >>"$W/made"
echo '{"paired":true}'
[ "${5:-}" = origin ] && echo "CANARY_TUNNEL_URL=https://canary-tunnel.example.test/"
exit 0
F
chmod +x "$w/docker" "$w/setup"
run() { W=$w DOCKER=$w/docker SETUP=$w/setup ETC=$w/etc VAR=$w/var OWNER=$(id -u):$(id -g) IP=true ROUTE_SET=${ROUTE_SET-route set next} sh "$here/install.sh" "$@" >"$w/out" 2>&1; }
fail() { echo "FAIL: $1"; cat "$w/out" "$w/setup.log" 2>/dev/null; exit 1; }
has() { grep -qx -- "$2" "$w/etc/$1" || fail "$1 lacks '$2'"; }

run "$w/cfg" || fail "install"
for f in status.json status.key canary.key machines.known_hosts canary.env account.env browser-canary.env browser-canary/email browser-canary/password; do
  [ "$(stat -c %a "$w/etc/$f")" = 400 ] || fail "$f is not mode 0400"
done
[ "$(wc -l <"$w/setup.log")" = 3 ] || fail "three machines expected"
grep -q '^pb-canary-a name=canary-device-a token=echo token server=https://api.example.test key=.*canary.key.pub args=--network pb-probe --oom-score-adj 800 --cpu-shares 128 origin$' "$w/setup.log" || fail "machine a"
grep -q '^pb-canary-b name=canary-device-b token=echo token ' "$w/setup.log" || fail "machine b"
grep -q '^pb-pair name=canary-device-pair token= ' "$w/setup.log" || fail "the pair machine is installed without a token (the account probe enrolls on it)"
has canary.env "CANARY_TUNNEL_URL=https://canary-tunnel.example.test/"; has canary.env "CANARY_A=canary-device-a"; has canary.env "CANARY_B=canary-device-b"
has account.env "ACCOUNT_PREFIX=canary-pair-device-"; has browser-canary.env "BROWSER_CANARY_MACHINES=canary-device-"
has canary.env "CANARY_ENV_NAME=PROBE_ENV"; ! grep -q '^CANARY_EDGES\|^PROBE_STEPS' "$w/etc/canary.env" || fail "edges and steps are not configured by hand"
grep -q '^RUN_A=ssh .* pbt@pb-canary-a env HOME=/home/pbt$' "$w/etc/canary.env" || fail "RUN_A"
grep -q 'UserKnownHostsFile=/config/pair.known_hosts .* pbt@pb-pair ' "$w/etc/account.env" || fail "ACCOUNT_RUN"
has account.env "ACCOUNT_SERVER=https://api.example.test"; has browser-canary.env "BROWSER_CANARY_CONSOLE=https://console.example.test"
[ "$(cut -d' ' -f1 "$w/etc/machines.known_hosts" | tr '\n' ' ')" = "pb-canary-a pb-canary-b pb-pair " ] || fail "known hosts"
grep -q 'compose -f .*compose.yaml up -d --build --force-recreate' "$w/docker.log" || fail "compose up"
for c in pb-canary-a pb-canary-b pb-pair; do grep -qx "exec -u pbt -e HOME=/home/pbt $c /usr/local/bin/pb route set next" "$w/docker.log" || fail "route=next on $c"; done

: >"$w/setup.log"; run "$w/cfg" || fail "second install"              # the machines exist now: kept, never remade
[ ! -s "$w/setup.log" ] || fail "an existing machine was made again"
has canary.env "CANARY_TUNNEL_URL=https://canary-tunnel.example.test/"   # and the tunnel URL is carried over

! ROUTE_SET= run "$w/cfg" || fail "no route command must refuse"; grep -q 'ROUTE_SET is not set' "$w/out" || fail "the refusal names ROUTE_SET"
sed -i 's/^CANARY_ENV_VALUE=.*/CANARY_ENV_VALUE="a # b"/' "$w/cfg/device.env"; ! run "$w/cfg" || fail "a value docker compose would change must refuse"; grep -q 'CANARY_ENV_VALUE in device.env' "$w/out" || fail "the refusal names the variable"
sed -i 's/^CANARY_ENV_VALUE=.*/CANARY_ENV_VALUE=fixture/' "$w/cfg/device.env"
printf '{"vantage":"Box-1"}\n' >"$w/cfg/status.json"; ! run "$w/cfg" || fail "a device name with a capital or a dash must refuse"; grep -q 'no "vantage"' "$w/out" || fail "the refusal names the vantage"
for bad in pair relay abcdefghijklmnopqrstuvwxyz; do printf '{"vantage":"%s"}\n' "$bad" >"$w/cfg/status.json"; ! run "$w/cfg" || fail "device name $bad must refuse"; done
printf '{"vantage":"device"}\n' >"$w/cfg/status.json"
rm -f "$w/cfg/status.key"; ! run "$w/cfg" || fail "a missing status.key must refuse"; grep -q 'status.key is missing' "$w/out" || fail "the refusal names the file"
echo ok
