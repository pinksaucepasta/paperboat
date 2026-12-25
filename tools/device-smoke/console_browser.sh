#!/usr/bin/env bash
# The browser for console checks and pictures, off the controller: a CircleCI machine started for the job and ended after it
# (circlepool.sh; it also ends by itself after 60 minutes), with a Playwright server in a container (loopback only, secret
# ws path) reached through an SSH forward. One machine per checkout. Idempotent.
#   eval "$(tools/device-smoke/console_browser.sh up)"   # prints the exports a console row needs; scripts stay here
#   tools/device-smoke/console_browser.sh run 'CMD'      # CMD in console/ on the machine, on a copy of this checkout
#   tools/device-smoke/console_browser.sh down           # end the machine
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
ROOT=$(git rev-parse --show-toplevel)
KEY=$(printf %s "$ROOT" | sha256sum | cut -c1-8)
REAL=${PW_REAL_MODULE:-$HOME/.config/paperboat-dev/pw/node_modules/playwright-core/index.mjs}
DIR=$HOME/.config/paperboat-dev/console-browser/$KEY
URLFILE=$DIR/url SOCK=$HOME/.ssh/cb-$KEY.sock
RUNNER=${PB_RUNNER:-$HOME/bin/runner}
PORT=3979 # on the machine
export CIRCLEPOOL_OWNER=$ROOT
VERSION=$(node -p "require('$(dirname "$REAL")/package.json').version")
SSH=(ssh -o BatchMode=yes -o ConnectTimeout=15)
die() { echo "console browser: $*" >&2; exit 1; }
machine() { cat "$DIR/machine" 2>/dev/null || true; }
# Ours only while the slot's last dispatch is the one we made: its next machine may be another checkout's.
ours() { local m; m=$(machine); [ -n "$m" ] && [ -s "$DIR/run" ] && cmp -s "$DIR/run" "$HOME/.ssh/circlepool-claims/${m#circlepool-}.run"; }
answers() { "${SSH[@]}" "$(machine)" true </dev/null >/dev/null 2>&1; }
forward_down() { [ ! -S "$SOCK" ] || ssh -S "$SOCK" -O exit x >/dev/null 2>&1 || true; rm -f "$SOCK" "$URLFILE"; }
alive() { [ -s "$URLFILE" ] && PW_REAL_MODULE=$REAL PW_REMOTE_FILE=$URLFILE timeout 40 node --input-type=module -e "const {chromium}=await import('$HERE/remote_browser.mjs'); const b=await chromium.launch(); await b.close()" >/dev/null 2>&1; }

down() {
  local m; m=$(machine)
  forward_down
  [ -n "$m" ] || return 0
  if ours; then POOL_END=1 "$HERE/circlepool.sh" stop "${m#circlepool-}" >&2 || die "could not end $m; it ends by itself within 60 minutes"; fi
  [ ! -x "$RUNNER" ] || "$RUNNER" free "$m" >&2 || true
  rm -rf "$DIR"
}

# CircleCI queues the job while other runs hold the plan's machines: the dispatch is noted first, so a caller that stops
# waiting goes on with the same machine next time, and 'down' cancels it.
start() {
  local out n
  if ! { ours && [ ! -e "$DIR/ready" ]; }; then
    forward_down; rm -rf "$DIR"; (umask 077; mkdir -p "$DIR")
    out=$(CIRCLEPOOL_SSH_WAIT=0 "$HERE/circlepool.sh" start 1 2>&1) || die "no CircleCI machine: $out"
    n=$(sed -n 's/^started machines \([0-9]*\) .*/\1/p' <<<"$out")
    [ -n "$n" ] || die "no CircleCI machine: $out"
    echo "circlepool-$n" >"$DIR/machine"
    cp "$HOME/.ssh/circlepool-claims/$n.run" "$DIR/run"
  fi
  echo "console browser: waiting for $(machine) (a minute, or as long as CircleCI queues the job)" >&2
  for _ in $(seq 270); do answers && break; sleep 10; done
  answers || die "$(machine) is still queued: run this again to go on waiting, or 'down' to cancel it"
  touch "$DIR/ready"
  [ ! -x "$RUNNER" ] || "$RUNNER" guard "$(machine)" "console browser: $ROOT" $$ >/dev/null
}

up() {
  local m lport ws
  { ours && answers; } || start
  alive && return
  m=$(machine); forward_down
  lport=$(python3 -c 'import socket;s=socket.socket();s.bind(("127.0.0.1",0));print(s.getsockname()[1])')
  ws=$(python3 -c 'import secrets;print(secrets.token_hex(16))')
  (umask 077; echo "ws://127.0.0.1:$lport/$ws" >"$URLFILE")
  "${SSH[@]}" "$m" "mkdir -p pw-$VERSION/node_modules"
  tar -C "$(dirname "$(dirname "$REAL")")" -cf - playwright-core | "${SSH[@]}" "$m" "tar -C pw-$VERSION/node_modules -xf -"
  # Host network, so the browser reaches a console that `run` serves on the machine; the server itself stays on loopback.
  printf '%s\n' "$ws" | "${SSH[@]}" "$m" "read -r ws; (umask 077; echo ws://127.0.0.1:$PORT/\$ws >pw.url); docker rm -f pb-console-pw >/dev/null 2>&1 || true; docker run -d --name pb-console-pw --init --ipc=host --network host -v \$HOME/pw-$VERSION:/pw:ro mcr.microsoft.com/playwright:v$VERSION-noble node /pw/node_modules/playwright-core/cli.js run-server --port $PORT --host 127.0.0.1 --path /\$ws >/dev/null"
  ssh -f -N -M -S "$SOCK" -o BatchMode=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=30 -L "127.0.0.1:$lport:127.0.0.1:$PORT" "$m" </dev/null >/dev/null 2>&1 9>&-
  for _ in 1 2 3 4 5 6; do alive && return; sleep 5; done
  die "the browser on $m does not answer"
}

# The console is built and served on the machine: nothing heavy runs here. CMD's background processes end with it.
run() {
  local m bun; m=$(machine)
  bun=$(sed -n 's/.*"packageManager": "bun@\(.*\)".*/\1/p' "$ROOT/console/package.json")
  git -C "$ROOT" ls-files -coz --exclude-standard | tar -C "$ROOT" --null --ignore-failed-read -T - -czf - 2>/dev/null |
    "${SSH[@]}" "$m" 'rm -rf pb.new && mkdir -p pb.new pb && tar -C pb.new -xzf - && rsync -a --delete --exclude node_modules --exclude .next pb.new/ pb/'
  { cat <<REMOTE
set -euo pipefail
trap 'rc=\$?; trap "" TERM; kill 0; exit \$rc' EXIT
export PATH=\$HOME/.bun/bin:\$PATH
[ "\$(bun --version 2>/dev/null)" = "$bun" ] || curl -fsSL https://bun.sh/install | bash -s "bun-v$bun" >/dev/null
gobin=\$(\$HOME/pb/tools/go-ensure.sh); export PATH=\$gobin:\$PATH GOTOOLCHAIN=local
export PW_REAL_MODULE=\$HOME/pw-$VERSION/node_modules/playwright-core/index.mjs PW_REMOTE_FILE=\$HOME/pw.url
export PW_MODULE=\$HOME/pb/tools/device-smoke/remote_browser.mjs NODE_OPTIONS=--import=\$HOME/pb/tools/device-smoke/remote_browser_register.mjs
cd \$HOME/pb && bun install --frozen-lockfile >/dev/null
cd console
REMOTE
    printf '%s\n' "$1"; } | "${SSH[@]}" "$m" 'setsid -w bash -s'
}

mkdir -p "$HOME/.ssh"
case ${1:-up} in
  down) down ;;
  up | run)
    { flock -w 2800 9; up; } 9>"$HOME/.ssh/cb-$KEY.lock"
    if [ "${1:-up}" = run ]; then
      [ $# -eq 2 ] || die "usage: console_browser.sh run 'CMD'"
      run "$2"
    else
      printf 'export BROWSER_MACHINE=%q PW_REAL_MODULE=%q PW_REMOTE_FILE=%q SMOKE_PW_MODULE=%q PW_MODULE=%q NODE_OPTIONS=%q\n' "$(machine)" "$REAL" "$URLFILE" "$HERE/remote_browser.mjs" "$HERE/remote_browser.mjs" "--import=$HERE/remote_browser_register.mjs"
    fi ;;
  *) die "usage: console_browser.sh up | run 'CMD' | down" ;;
esac
