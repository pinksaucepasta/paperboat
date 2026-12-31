#!/usr/bin/env bash
# `make dev` as a new contributor uses it (tools/ci-job.sh dev, .github/workflows/dev.yml): first start, sign in to console and admin
# panel, on Linux join a pb in a container and open a tunnel through the node, change the server and the console and see both, a build
# error, stop, start again with the data there, reset. It edits two source files and puts them back. A step in ( ) that fails does not
# end the run: the steps after it still say what they find.
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD log=$PWD/.dev-check.log box=dev-check-box second=dev-check-second pid="" failed=""
browser() { node tools/dev-check.mjs "$@"; }
fail() { echo "DEV CHECK FAILED: $*" >&2; grep '^server ' "$log" | grep -E 'WARN|ERROR' | tail -n 20 >&2; tail -n 60 "$log" >&2; exit 1; }
cleanup() {
  git checkout -q -- server/internal/httpapi/operator_auth_handlers.go packages/ui/components/sign-in-form.tsx
  docker rm -f "$box" "$second" >/dev/null 2>&1 || true
  [ -z "$pid" ] || kill -TERM "$pid" 2>/dev/null || true
}
trap cleanup EXIT
step() { printf '\n== %s\n' "$*"; }
until_true() { local bound=$1; shift; for _ in $(seq "$bound"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

box_state() { # what the container's ($1, or the first one's) Paperboat says of itself
  local box=${1:-$box}
  echo "-- pb status of $box"; docker exec "$box" pb status --json || true
  echo "-- the end of its daemon's log"
  docker exec "$box" sh -c 'find /root /tmp /run /var -name "*.log" -path "*aperboat*" -size +0 2>/dev/null | while read -r log; do echo "$log"; tail -n 40 "$log"; done' |
    sed -E 's/(eyJ|pbt?_|Bearer )[A-Za-z0-9._-]+/<redacted>/g' || true
} >&2

join_box() { # container, name: a new container pairs with the owner's account
  local add_host s3
  browser token >.dev/check-token || fail "no enrollment token"
  add_host=$(grep -o 'api.localhost:[0-9.]* ' "$log" | head -n1)
  s3=s3.${add_host#api.}
  docker run -d --name "$1" --hostname "$2" --add-host "${add_host% }" --add-host "${s3% }" -v "$root/.dev/bin/pb:/opt/pb:ro" -v "$root/.dev/certificates/ca.pem:/opt/ca.pem:ro" \
    -v "$root/.dev/check-token:/opt/token:ro" -e SSL_CERT_FILE=/opt/ca.pem python:3.13-slim sleep infinity >/dev/null || fail "no container"
  docker exec "$1" /opt/pb install || fail "pb install"
  docker exec "$1" sh -c "install -m 0600 /opt/token /root/token && pb pair --enrollment-token-file /root/token --name $2 --json" || fail "pb pair"
}

execs() { # container: pb exec there reaches the machine box within 15 s; when it does not, how long it takes is said as well
  local began=$SECONDS took tries=0 said
  while ! said=$(timeout 60 docker exec "$1" pb exec box -- true 2>&1); do
    tries=$((tries + 1))
    [ "$tries" -gt 3 ] || echo "pb exec from $1 after $((SECONDS - began)) s: $said"
    [ $((SECONDS - began)) -lt 480 ] || break
    sleep 1
  done
  took=$((SECONDS - began))
  [ "$took" -gt 15 ] || { echo "pb exec from $1 to box works after $took s"; return 0; }
  box_state "$box"; [ "$1" = "$box" ] || box_state "$1"
  fail "pb exec from $1 to box took $took s and $tries refusals, the last answer: $said"
}

start() { # prints how long it took; the program itself, so that the signal of stop reaches it as Ctrl+C does
  local began=$SECONDS
  : >"$log"
  make dev >"$log" 2>&1 & pid=$!
  until grep -q 'Ctrl+C stops it' "$log"; do
    kill -0 "$pid" 2>/dev/null || fail "make dev ended"
    [ $((SECONDS - began)) -lt 1500 ] || fail "make dev is not ready"
    sleep 1
  done
  echo "$1: $((SECONDS - began)) s"
}
stop() {
  local began=$SECONDS
  pkill -INT -f "$root/.dev/bin/paperboat-dev up" || fail "make dev does not run"
  wait "$pid" || fail "make dev ended with an error"
  pid=""
  echo "stopped in $((SECONDS - began)) s"
  ! pgrep -fl "$root/.dev/bin/|next dev|next-server" || fail "a part goes on running"
  ! docker ps --format '{{.Names}}' 2>/dev/null | grep -E 'paperboat-(dev|pbh)' || fail "a container goes on running"
}

step "a taken port is named before anything starts"
python3 -m http.server 3100 --bind 127.0.0.1 >/dev/null 2>&1 & blocker=$!
until_true 20 curl -fs http://127.0.0.1:3100/
! make dev >"$log" 2>&1 || fail "make dev started with port 3100 taken"
grep -q 'TCP port 3100 on 127.0.0.1 is taken; the console needs it' "$log" || fail "the taken port is not named"
kill "$blocker"; wait "$blocker" 2>/dev/null || true
[ ! -d .dev/database ] || fail "something was started"

step "first start"
start "first start"
sed -n '/Paperboat runs/,$p' "$log" | sed 's/password [^ ]*/password .../'
[ -z "$(git status --porcelain)" ] || { git status --porcelain; git --no-pager diff; echo "DEV CHECK FAILED: make dev changed files outside .dev"; failed=1; }

step "sign in to the console and the admin panel"
( browser signin || fail "sign-in" ) || failed=1

if [ "$(uname)" = Linux ]; then
  step "join a container and open a tunnel through the node"
  (
  join_box "$box" box
  # Now, while it is the account's only machine that is there (the sample ones are rows without a peer): what a new customer has.
  bad=""
  ( execs "$box" ) || bad=1
  ( join_box "$second" second && execs "$second" ) || bad=1
  docker exec "$box" sh -c 'mkdir -p /srv/site && echo "tunnel works" >/srv/site/index.html'
  docker exec -d "$box" python3 -m http.server 8000 --bind 127.0.0.1 --directory /srv/site
  opened="" url=""
  for _ in $(seq 30); do # the machine's way to the node opens a moment after it joined
    opened=$(docker exec "$box" pb tunnel 8000 --background --ttl 30m --json 2>&1) && break
    sleep 2
  done
  url=$(grep -o 'https://[a-z0-9.-]*\.tunnel\.localhost' <<<"$opened" | head -n1) || { box_state; fail "no tunnel: $opened"; }
  until_true 60 sh -c "curl -fsSL --cacert .dev/certificates/ca.pem $url/ | grep -q 'tunnel works'" || { box_state; fail "$url does not answer: $(curl -sSi --cacert .dev/certificates/ca.pem "$url/" 2>&1 | head -n 20)"; }
  echo "$url answers"
  [ -z "$bad" ]
  ) || failed=1
fi

step "what a self-hosted server has beside it"
(
if docker version >/dev/null 2>&1; then
  uploaded=$(docker exec "$box" pb bugreport --json 2>&1) || fail "pb bugreport: $uploaded"
  grep -q '"uploaded": *true' <<<"$uploaded" || fail "nothing was stored: $uploaded"
  echo "a file of pb is in the file storage"
  browser services full || fail "file storage, error tracker or watcher"
  # Its daily and size limits are set once a minute: a tracker that takes nothing takes errors again.
  tracker_sql() { docker exec "$(docker ps --format '{{.Names}}' | grep 'paperboat-dev-.*-database')" psql -U postgres -Atc "$1" paperboat_glitchtip; }
  tracker_sql "update organizations_ext_organization set is_accepting_events=false" >/dev/null
  accepts() { [ "$(tracker_sql 'select bool_and(is_accepting_events) from organizations_ext_organization')" = t ]; }
  until_true 150 accepts || fail "nothing holds the error tracker to its limits: $(grep 'error tracker has a problem' "$log")"
  echo "the error tracker is held to its limits"
else
  grep -q 'no file storage and no error tracker' "$log" || fail "make dev does not say what is missing without Docker"
  browser services || fail "watcher"
fi
until_true 60 grep -q 'services .*there is no mail server' "$log" || fail "the watcher does not say that it cannot mail"
) || failed=1

changed() { answer | grep -q 'CHANGED panel'; }
step "a change of the server"
answer() { curl -s -X POST -H 'Origin: https://elsewhere.example.test' -H 'Content-Type: application/json' -d '{}' http://127.0.0.1:8080/v1/operator/login; }
(
answer | grep -q 'come from the admin panel' || fail "unexpected answer: $(answer)"
began=$SECONDS console=$(pgrep -f 'next dev' | sort | head -n1)
perl -pi -e 's/come from the admin panel\. Reload/come from the CHANGED panel. Reload/' server/internal/httpapi/operator_auth_handlers.go
until_true 300 changed || fail "the changed server does not answer"
echo "the server's change shows after $((SECONDS - began)) s"
[ "$console" = "$(pgrep -f 'next dev' | sort | head -n1)" ] || fail "the console was restarted too"
) || failed=1

step "a build error leaves the running server alone"
(
echo 'broken' >>server/internal/httpapi/operator_auth_handlers.go
until_true 300 grep -q 'does not build; what ran before goes on running' "$log" || fail "the build error is not shown"
changed || fail "the server stopped"
git checkout -q -- server/internal/httpapi/operator_auth_handlers.go
until_true 300 sh -c "curl -s -X POST -H 'Origin: https://elsewhere.example.test' -H 'Content-Type: application/json' -d '{}' http://127.0.0.1:8080/v1/operator/login | grep -q 'come from the admin panel'" || fail "the server does not come back"
) || failed=1
git checkout -q -- server/internal/httpapi/operator_auth_handlers.go

step "a change of the console shows in the open page"
( browser reload || fail "the console does not reload by itself" ) || failed=1

step "stop, and start again with the data"
stop
start "second start"
( browser again || fail "the data is gone" ) || failed=1

step "start over"
! make dev-reset >/dev/null 2>&1 || fail "make dev-reset ran beside make dev"
stop
make dev-reset
[ ! -e .dev/accounts.json ] && [ ! -e .dev/database ] && [ ! -e .dev/server ] && [ ! -e .dev/services ] || fail "data is left: $(ls .dev)"
[ -e .dev/certificates/ca.pem ] || fail "the certificate authority is gone"
start "start after make dev-reset"
( browser signin || fail "sign-in after the reset" ) || failed=1
stop
[ -z "$failed" ] || { echo "DEV CHECK FAILED: see above"; exit 1; }
echo "DEV CHECK PASSED"
