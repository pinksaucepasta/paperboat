#!/usr/bin/env bash
# Release rehearsal (deploy/README.md "Release deploy"): the whole deploy/release.py flow on one throwaway CircleCI machine
# (tools/ci-job.sh job `release`; tools/circle-test.sh release). Everything is built here and gone with the job:
# PostgreSQL, pbh built from this commit running the server as production does (`pbh apply`, systemd, its own
# Caddy with the internal CA, PAPERBOAT_ENV=production), three stand-in edge+relay "regions" (india, eu, us; containers
# replaced the way pbh install replaces them) and a two-slot console. Three runs, each checked:
#   1. the good build, with the checks forced red once pbh routes 5% to it: release.py aborts pbh, which sends every
#      request back to the current server and stops the new one (`Paperboat-Route: next` reached the new one first)
#   2. the good build: every step green; while pbh upgrades, `Paperboat-Route: next` reaches the new server, about 5%
#      of new clients are placed on it, sticky by cookie; at the end the new server alone serves
#   3. the good build with EU's new edge broken: red at regions, EU back on the old images, India stays new, US untouched
# India is a real relay+edge node: pbh from this commit in a throwaway systemd host on this machine, reached over ssh,
# updated by release.py's own regions step (pbh install --relay-image --edge-image); EU and US are stand-ins.
# Across all three runs a watcher asks the API every 0.2 s: every answer must be 200 (no gap at any switch).
# Stand-ins, not production code: the regions' install command, the direct checks (the API check of status_report.py --check
# plus a broken-region flag; its nodes are not in the database, so deploy/direct_checks.py itself runs only in its own test), the WorkOS/Cloudflare/object-store secrets (never called here) and the console slot swap
# (the same swap-then-check-then-fall-back as tools/console-prod.sh, which needs the GitHub console build and a real host).
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
commit=$(git -C "$repo" rev-parse HEAD)
work=$HOME/release-rehearsal
step() { printf '\n=== %s ===\n' "$*"; }
trap 'jobs -p | xargs -r kill 2>/dev/null || true' EXIT # a background sampler or watcher must not keep the job open
fail() { echo "REHEARSAL FAILED: $*" >&2; sudo journalctl -u paperboat-selfhost --no-pager -n 80 >&2 || true; exit 1; }
domain=rehearsal.test api=api.rehearsal.test pbh_state=/var/lib/paperboat-selfhost
proxy_image="caddy:2@sha256:ba5419d52b77fc3e52d78418342ed27f009d9d36dbae790d12a5dfbbde1b4ab7" # release.yml's pinned Caddy

step "the console, admin and core server images, started and stopped"
"$repo/tools/test-web-images.sh" || fail "web images"

step "images (server from $commit) and pbh"
build_server() { docker build -q -t "$1" --build-arg PAPERBOAT_EDITION=ee --build-arg PAPERBOAT_VERSION="$2" --build-arg PAPERBOAT_COMMIT="$commit" \
  --build-arg PAPERBOAT_DEFAULT_RELEASE_BASE_URL="https://get.$domain" -f "$repo/server/deploy/Dockerfile" "$repo" >/dev/null; }
build_server paperboat-server:new 2026.01.01.2
build_server paperboat-server:current 2026.01.01.1 # its own version, so an answer names the server that gave it
for role in relay edge; do # the real images: India runs them under pbh; the stand-in regions only need the labels
  docker build -q -t "rehearsal-$role:new" --build-arg PAPERBOAT_VERSION=2026.01.01.2 --build-arg PAPERBOAT_COMMIT="$commit" \
    -f "$repo/$role/deploy/Dockerfile" "$repo" >/dev/null
  printf 'FROM rehearsal-%s:new\nLABEL org.opencontainers.image.revision=%s org.opencontainers.image.version=2026.01.01.1\n' \
    "$role" "$(printf '0%.0s' {1..40})" | docker build -q -t "rehearsal-$role:old" - >/dev/null
done
gobin=$("$repo/tools/go-ensure.sh"); export PATH=$gobin:$PATH GOTOOLCHAIN=local
# The current server comes the way a release's does: from a registry, by the digest in the image list beside pbh.
docker run -d --name rh-registry -p 127.0.0.1:5000:5000 registry:2 >/dev/null
current=127.0.0.1:5000/paperboat-server:current
docker tag paperboat-server:current "$current"
for _ in $(seq 30); do curl -fsS -o /dev/null http://127.0.0.1:5000/v2/ 2>/dev/null && break; sleep 1; done
docker push -q "$current" >/dev/null
current_digest=$(docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$current" | sed -n 's#^127.0.0.1:5000/.*@##p' | head -n1)
[[ "$current_digest" =~ ^sha256:[0-9a-f]{64}$ ]] || fail "the registry gave no digest: $current_digest"
# pbh takes an image only by its content. The new server comes from the registry too; India has none, so the node images go by ID.
docker tag paperboat-server:new 127.0.0.1:5000/paperboat-server:new && docker push -q 127.0.0.1:5000/paperboat-server:new >/dev/null
server_new=127.0.0.1:5000/paperboat-server:new@$(docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' 127.0.0.1:5000/paperboat-server:new | sed -n 's#^127.0.0.1:5000/.*@##p' | head -n1)
id() { docker image inspect -f '{{.Id}}' "$1"; }
relay_old=$(id rehearsal-relay:old) relay_new=$(id rehearsal-relay:new) edge_old=$(id rehearsal-edge:old) edge_new=$(id rehearsal-edge:new)
printf '{"version":"2026.01.01.1","images":{"server":"%s@%s","caddy":"%s"}}\n' "$current" "$current_digest" "$proxy_image" > /tmp/images.json
(cd "$repo/helper" && CGO_ENABLED=0 go build -trimpath -o /tmp/pbh -ldflags "-X main.version=2026.01.01.1 -X main.commit=$commit \
  -X main.defaultAddressURL=https://$api/selfhost/address -X main.defaultReleaseURL=https://get.$domain/tuf" ./cmd/pbh)
sudo install -D -m 0755 /tmp/pbh /usr/local/lib/paperboat-selfhost/pbh && sudo install -m 0755 /tmp/pbh /usr/local/bin/pbh
sudo install -m 0644 /tmp/images.json /usr/local/lib/paperboat-selfhost/images.json

step "stack: PostgreSQL, then pbh apply"
rm -rf "$work"; mkdir -p "$work"/{secrets,probe,console}; chmod 700 "$work"; cd "$work"
cp "$repo"/tools/probe/status_report.py probe/
pw=$(python3 -c 'import secrets; print(secrets.token_hex(16))')
(umask 077; printf %s "$pw" > secrets/pg; printf 'postgres://paperboat:%s@127.0.0.1:55432/paperboat?sslmode=disable' "$pw" > secrets/db
  for f in workos access secret; do printf 'rehearsal-%s' "$f" > secrets/$f; done
  printf '{"api_token":"rehearsal-dns"}' > secrets/dns)
docker run -d --name rh-postgres -p 127.0.0.1:55432:5432 -e POSTGRES_DB=paperboat -e POSTGRES_USER=paperboat \
  -e POSTGRES_PASSWORD_FILE=/run/secrets/pg \
  -v "$work/secrets/pg:/run/secrets/pg:ro" postgres:17 >/dev/null
for _ in $(seq 60); do docker exec rh-postgres pg_isready -U paperboat -h 127.0.0.1 >/dev/null 2>&1 && break; sleep 1; done
command -v psql >/dev/null || { sudo apt-get update -qq; sudo apt-get install -y -qq --no-install-recommends postgresql-client >/dev/null; }
printf '127.0.0.1 %s get.%s\n' "$api" "$domain" | sudo tee -a /etc/hosts >/dev/null
# The server's one settings file: plain settings, secrets inline and as NAME_FILE (pbh copies them owner-only).
cat > server.env <<EOF
PAPERBOAT_PARTS=server
PAPERBOAT_DOMAIN=$domain
PAPERBOAT_OPERATOR_EMAIL=ops@$domain
PAPERBOAT_ADDRESS=$(hostname -I | awk '{print $1}')
PAPERBOAT_DATABASE_DSN_FILE=$work/secrets/db
PAPERBOAT_WORKOS_CLIENT_ID=client_rehearsal
PAPERBOAT_WORKOS_API_KEY_FILE=$work/secrets/workos
PAPERBOAT_WORKOS_ACTIONS_SECRET=rehearsal-actions
PAPERBOAT_PRIVACY_URL=https://$domain/legal/privacy/
PAPERBOAT_STRIPE_API_KEY=sk_test_rehearsal
PAPERBOAT_STRIPE_WEBHOOK_SECRET=whsec_rehearsal
PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare
PAPERBOAT_CERTIFICATES_DNS_SETTINGS_FILE=$work/secrets/dns
PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT=https://objects.$domain
PAPERBOAT_DIAGNOSTICS_OBJECT_REGION=us-east-1
PAPERBOAT_DIAGNOSTICS_OBJECT_BUCKET=rehearsal
PAPERBOAT_DIAGNOSTICS_FORCE_PATH_STYLE=true
PAPERBOAT_DIAGNOSTICS_ACCESS_KEY_FILE=$work/secrets/access
PAPERBOAT_DIAGNOSTICS_SECRET_KEY_FILE=$work/secrets/secret
EOF
sudo install -D -m 0600 server.env /etc/paperboat/paperboat.env && rm server.env
sudo pbh apply --tls internal || fail "pbh apply"
sudo cp "$pbh_state/server/internal-ca.crt" /usr/local/share/ca-certificates/release-rehearsal.crt && sudo update-ca-certificates >/dev/null
version() { curl -fsS "$@" "https://$api/v1/server-version" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["version"])'; }
[ "$(version)" = 2026.01.01.1 ] || fail "the current server does not answer through pbh's Caddy"
sudo grep -qF "\"$current@$current_digest\"" "$pbh_state/server.json" || fail "pbh did not run the server its image list names by digest"
( while [ ! -e "$work/watch-stop" ]; do curl -s -o /dev/null -w '%{http_code}\n' --max-time 5 "https://$api/v1/server-version"; sleep 0.2; done > "$work/watch.txt" ) &
watcher=$!

step "India: a real relay+edge node under pbh, in a throwaway systemd host (tools/fresh-host.sh), reached over ssh"
docker=docker base=ubuntu:24.04 platform='' name=rh-india; mkdir -p "$work/india"; work_saved=$work; work=$work/india
. "$repo/tools/fresh-host.sh"; fresh_host_up; work=$work_saved
inside 'apt-get update -qq && apt-get install -y -qq --no-install-recommends docker.io openssh-server >/dev/null && systemctl start docker ssh'
ssh-keygen -q -t ed25519 -N '' -f "$work/india-key"
docker cp "$work/india-key.pub" rh-india:/root/india-key.pub
inside 'install -d -m 700 /root/.ssh && install -m 600 /root/india-key.pub /root/.ssh/authorized_keys'
india_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' rh-india)
mkdir -p ~/.ssh && printf 'Host rh-india\n  HostName %s\n  User root\n  IdentityFile %s\n  StrictHostKeyChecking no\n  UserKnownHostsFile /dev/null\n  LogLevel ERROR\n' \
  "$india_ip" "$work/india-key" >> ~/.ssh/config
docker cp /tmp/pbh rh-india:/tmp/pbh
inside 'install -D -m 0755 /tmp/pbh /usr/local/lib/paperboat-selfhost/pbh && install -m 0755 /tmp/pbh /usr/local/bin/pbh'
docker save rehearsal-relay:old rehearsal-relay:new rehearsal-edge:old rehearsal-edge:new | docker exec -i rh-india docker load >/dev/null
[ "$(ssh rh-india "docker image inspect -f '{{.Id}}' rehearsal-relay:old rehearsal-relay:new rehearsal-edge:old rehearsal-edge:new")" = "$(printf '%s\n' "$relay_old" "$relay_new" "$edge_old" "$edge_new")" ] ||
  fail "India's Docker gives the loaded images other IDs"
# A node is only installed with an install line. This stand-in server says where the line's node goes and then does not add it, which leaves
# what the rehearsal needs: an installed node.
line_ip=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.Gateway}}{{end}}' rh-india)
openssl req -x509 -newkey rsa:2048 -nodes -keyout line.key -out line.crt -days 2 -subj /CN=rehearsal -addext "subjectAltName=IP:$line_ip" 2>/dev/null
cat > line.py <<'PY'
import http.server, json, ssl, sys
class Line(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        asked = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        refused = "address" in asked
        body = {"error": {"code": "join_refused", "message": "the stand-in adds nothing"}} if refused else {"data": {"region": "india", "name": "India"}}
        self.send_response(409 if refused else 200)
        self.end_headers()
        self.wfile.write(json.dumps(body).encode())
server = http.server.ThreadingHTTPServer((sys.argv[1], 8444), Line)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("line.crt", "line.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PY
python3 -I line.py "$line_ip" > line.log 2>&1 &
line_server=$!
docker cp line.crt rh-india:/tmp/line.crt
inside '(umask 077; echo pbj_rehearsal > /tmp/line)'
ssh rh-india "pbh install --api https://$line_ip:8444 --join-file /tmp/line --control-ca /tmp/line.crt --endpoint-host $india_ip --relay-image $relay_old --edge-image $edge_old" > india-install.log 2>&1 || true
grep -q 'the stand-in adds nothing' india-install.log && ssh rh-india 'systemctl is-active --quiet paperboat-selfhost.service' ||
  { tail -30 india-install.log line.log; fail "pbh install on India"; }
kill "$line_server"
# An unclaimed node runs no relay or edge container yet (the claim starts them): pbh's images.json is what it runs.
india_read="python3 -c \"import json; d = json.load(open('/var/lib/paperboat-selfhost/images.json')); print('india-relay', d['relay']); print('india-edge', d['tunnel'])\""
india_images() { ssh rh-india "$india_read"; }
india_images

cat > probe/status.json <<EOF
{"url": "https://status.invalid/api/probe", "vantage": "rehearsal", "key_file": "/dev/null",
 "net_urls": ["https://$api/healthz", "https://$api/readyz"],
 "checks": [{"unit": "api", "kind": "http", "url": "https://$api/readyz"}]}
EOF
cat > checks.sh <<EOF
#!/bin/sh
# the API checks, no region broken, and India's pbh running
(cd $work/probe && STATUS_PROBE_CONFIG=status.json python3 status_report.py --check) || exit 1
for f in $work/broken-*; do [ -e "\$f" ] && { echo "\$f"; exit 1; }; done
ssh rh-india 'systemctl is-active --quiet paperboat-selfhost.service' || { echo "india: pbh is not active"; exit 1; }
EOF
cat > region.sh <<EOF
#!/bin/sh
# region <name> <relay> <edge>: replaces the region's containers; break-<name> makes its new version break the checks
set -eu
r=\$1; relay=\$2; edge=\$3
[ "\$r" = india ] && exec ssh rh-india "pbh install --relay-image \$relay --edge-image \$edge" # the real node
docker rm -f rh-\$r-relay rh-\$r-edge >/dev/null 2>&1 || true
docker create --name rh-\$r-relay "\$relay" >/dev/null # a stand-in only names its image: created, never started
docker create --name rh-\$r-edge "\$edge" >/dev/null
if [ -e $work/break-\$r ] && [ "\$relay" = $relay_new ]; then touch $work/broken-\$r; else rm -f $work/broken-\$r; fi
EOF
cat > console.sh <<EOF
#!/bin/sh
# console slot swap <commit>: the new slot starts in place of the old; when it does not answer, the old one serves again
dir=$work/console; old=\$(cat \$dir/slot 2>/dev/null || echo a); case \$old in a) new=b ;; *) new=a ;; esac
serve() { pkill -f "http.server 3100" 2>/dev/null; mkdir -p \$dir/\$1; [ -e \$dir/break ] && [ \$1 = \$new ] && return
  (cd \$dir/\$1 && nohup python3 -m http.server 3100 --bind 127.0.0.1 >/dev/null 2>&1 &); }
echo "\$1" > \$dir/\$new/index.html 2>/dev/null || { mkdir -p \$dir/\$new; echo "\$1" > \$dir/\$new/index.html; }
serve \$new
for _ in \$(seq 15); do curl -fsS -o /dev/null http://127.0.0.1:3100/ 2>/dev/null && { echo \$new > \$dir/slot; echo "console: serving \$new"; exit 0; }; sleep 1; done
serve \$old; echo "console: \$new did not answer; back on \$old" >&2; exit 1
EOF
# pgBackRest stand-in: the rehearsal's database has no backup repository; a healthy stanza with a backup that just ended.
cat > pgbackrest.sh <<'EOF'
#!/bin/sh
case "$*" in *info*) printf '[{"status":{"code":0,"message":"ok"},"backup":[{"timestamp":{"stop":%s}}]}]\n' "$(date +%s)" ;; esac
EOF
chmod +x checks.sh region.sh console.sh pgbackrest.sh
mkdir -p console/a && echo previous > console/a/index.html && echo a > console/slot && ./console.sh previous >/dev/null
for r in eu us; do ./region.sh $r "$relay_old" "$edge_old"; done

python3 - "$work" "$india_read" <<'EOF'
import json, sys
work, india = sys.argv[1], sys.argv[2]
# India is a real pbh node: release.py's own image read, Sentry files and pbh install; only the pull is skipped (the
# images were loaded there, there is no registry) and its images are read from images.json (unclaimed, it runs no
# container). EU and US are stand-ins.
revision = "docker image inspect --format '{{{{index .Config.Labels \"org.opencontainers.image.revision\"}}}}' {}"
cfg = {"require_main": False, "server_host": "local", "directory": work, "api_host": "api.rehearsal.test", "database_host": "local",
       "pgbackrest": f"{work}/pgbackrest.sh",
       "sql": "docker exec -i rh-postgres psql -U paperboat -XAt -d paperboat",
       "console": f"{work}/console.sh {{commit}}", "upgrade_steps": "5,50", "upgrade_hold_seconds": 40,
       "region_seconds": 20, "interval": 10, "state_dir": f"{work}/release-state",
       "checks": f"{work}/checks.sh",
       "regions": [{"name": "india", "host": "rh-india", "revision": "sudo -n " + revision, "images": india}] +
                  [{"name": n, "host": "local", "revision": revision,
                    "images": f"docker ps -a --no-trunc --filter name=rh-{n}- --format '{{{{.Names}}}} {{{{.Image}}}}'",
                    "install": f"{work}/region.sh {n} {{relay}} {{edge}}"} for n in ("eu", "us")]}
open(f"{work}/release.json", "w").write(json.dumps(cfg, indent=1))
EOF

release() { # release <log> <server image>: exit status of deploy/release.py
  local rc=0
  python3 -u "$repo/deploy/release.py" --config release.json --commit "$commit" --server-image "$2" \
    --relay-image "$relay_new" --edge-image "$edge_new" 2>&1 | grep -v 'rotated json files' | tee "$1" || true
  rc=$(python3 -c "import json,sys; s=json.load(open('release-state/$commit.json'))['steps']; print(0 if list(s.values())[-1]=='ok' and len(s)==5 else 1)")
  return "$rc"
}
image_of() { docker ps -a --no-trunc --filter "name=^$1\$" --format '{{.Image}}'; }
serving() { sh -c "$(python3 -c "import sys; sys.path.insert(0, '$repo/deploy'); import release; print(release.SERVING_IMAGE)")"; }
# split: pbh wrote the 5% route and Caddy runs it (pbh writes the file, then reloads: the first answer from the new
# server through Paperboat-Route: next marks the reload done).
split() { for _ in $(seq 900); do sudo grep -q 'lb_policy cookie' "$pbh_state/server/Caddyfile" && break; sleep 0.5; done
  for _ in $(seq 60); do [ "$(version -H 'Paperboat-Route: next')" = 2026.01.01.2 ] && return; sleep 0.5; done; }
servers() { docker ps --no-trunc --filter label=io.paperboat.pbh-owner --format '{{.Names}} {{.Image}}' | grep -- '-server-' | sort || true; }
steps() { python3 -c "import json; print(json.dumps(json.load(open('release-state/$commit.json'))['steps']))"; }

step "run 1: the checks red during the 5% step, rolled back"
( split; for _ in $(seq 10); do version -H 'Paperboat-Route: next'; done > next-red.txt; touch broken-server ) &
breaker=$!
release run-red.log "$server_new" && fail "a red check passed"
wait $breaker || true; rm -f broken-server
steps | grep -q '"server": "red: .*rolled back"' || fail "run 1 did not stop at server with a rollback: $(steps)"
grep -qx 2026.01.01.2 next-red.txt || fail "run 1: Paperboat-Route: next did not reach the new server: $(sort next-red.txt | uniq -c)"
grep -q 'update --abort\|stopped by pbh update --abort' run-red.log || fail "run 1: pbh was not asked to stop"
[ "$(serving)" = "$current@$current_digest" ] || fail "run 1 left $(serving) serving"
[ "$(servers | wc -l)" = 1 ] && servers | grep -qF " $current" || fail "run 1 left these servers: $(servers)"
sudo grep -q lb_policy "$pbh_state/server/Caddyfile" && fail "run 1 left an upgrade route"
[ "$(version)" = 2026.01.01.1 ] || fail "run 1: the current server does not answer"
grep -q 'paperboat-backup restore' run-red.log || fail "run 1 did not print the restore advice"
grep -q 'Restore point (UTC, before the first migration)' run-red.log || fail "run 1 did not print pbh's restore point"
rm -rf release-state

step "run 2: good build, every step"
( split
  sudo cat "$pbh_state/server/Caddyfile" > caddyfile-upgrade.txt
  for _ in $(seq 20); do version -H 'Paperboat-Route: next'; done | sort | uniq -c > next.txt
  for _ in $(seq 400); do
    h=$(curl -s -D - -o body.json "https://$api/v1/server-version")
    printf '%s %s\n' "$(printf '%s' "$h" | sed -n 's/^set-cookie: pb_server=\([^;]*\).*/\1/Ip' | tr -d '\r')" \
      "$(sed -n 's/.*"version":"\([^"]*\)".*/\1/p' body.json)"
  done | sort | uniq -c > traffic.txt
  c=$(sort -n traffic.txt | head -n1 | awk '{print $2}')
  for _ in $(seq 50); do version -H "Cookie: pb_server=$c"; done | sort | uniq -c > sticky.txt ) &
sampler=$!
release run-good.log "$server_new" || fail "the good build did not pass every step: $(steps)"
wait $sampler || true
echo "the proxy's Caddyfile during the 5% step:"; cat caddyfile-upgrade.txt
echo "Paperboat-Route: next (version per answer):"; cat next.txt
grep -qx ' *20 2026.01.01.2' next.txt || fail "requests with Paperboat-Route: next did not all reach the new server"
echo "traffic split (new clients: cookie, version):"; cat traffic.txt
new_share=$(awk '$3 == "2026.01.01.2" {print $1}' traffic.txt); total=$(awk '{s+=$1} END {print s}' traffic.txt)
[ "$(wc -l < traffic.txt)" = 2 ] && [ "${new_share:-0}" -ge 4 ] && [ "$new_share" -le 40 ] && [ "$total" -ge 380 ] ||
  fail "the new server's share of $total new clients was not about 5%: $(cat traffic.txt)"
echo "sticky (versions of 50 requests with the new server's cookie):"; cat sticky.txt
grep -qx ' *50 2026.01.01.2' sticky.txt || fail "a client with the new server's cookie was placed elsewhere"
[ "$(serving)" = "$server_new" ] || fail "run 2: $(serving) is configured, not the new build"
[ "$(servers | wc -l)" = 1 ] && servers | grep -qF " $server_new" || fail "run 2 left these servers: $(servers)"
[ "$(version)" = 2026.01.01.2 ] || fail "run 2: the new server does not answer"
sudo grep -q lb_policy "$pbh_state/server/Caddyfile" && fail "run 2 left an upgrade route"
for r in eu us; do [ "$(image_of rh-$r-edge)" = "$edge_new" ] || fail "run 2: $r is not on the new edge"; done
echo "India's images after pbh install of the new ones:"; india_images
india_images | grep -q -- "-relay $relay_new\$" && india_images | grep -q -- "-edge $edge_new\$" ||
  fail "run 2: India's pbh did not move to the new relay and edge"
ssh rh-india 'systemctl is-active --quiet paperboat-selfhost.service' || fail "run 2: India's pbh is not active"
grep -qx "$commit" console/"$(cat console/slot)"/index.html || fail "run 2: the console does not serve the release"
rm -rf release-state

step "run 3: EU's new edge breaks, red at regions"
for r in india eu us; do ./region.sh $r "$relay_old" "$edge_old"; done
us_before=$(docker inspect -f '{{.Id}}' rh-us-edge)
touch break-eu
release run-eu.log "$server_new" && fail "a broken EU passed"
steps | grep -q '"regions": "red: .*rolled back"' || fail "run 3 did not stop at regions with a rollback: $(steps)"
india_images | grep -q -- "-edge $edge_new\$" || fail "run 3: India is not on the new edge"
[ "$(image_of rh-eu-edge)" = "$edge_old" ] && [ "$(image_of rh-eu-relay)" = "$relay_old" ] || fail "run 3: EU was not rolled back"
[ "$(docker inspect -f '{{.Id}}' rh-us-edge)" = "$us_before" ] || fail "run 3: US was touched"
grep -q '"console"' release-state/"$commit".json && fail "run 3 went on to the console"
rm -f break-eu

touch watch-stop; wait $watcher || true
echo "API answers during the three runs:"; sort watch.txt | uniq -c
[ -s watch.txt ] && [ -z "$(grep -vx 200 watch.txt)" ] || fail "the API did not answer 200 every time: $(sort watch.txt | uniq -c)"

step "console fallback"
touch console/break; before=$(cat console/slot)
./console.sh fallback-check && fail "a console slot that does not answer was kept"
answered=false; for _ in $(seq 15); do curl -fsS -o /dev/null http://127.0.0.1:3100/ 2>/dev/null && { answered=true; break; }; sleep 1; done
[ "$(cat console/slot)" = "$before" ] && $answered || fail "the console did not fall back to $before"
rm -f console/break

echo "REHEARSAL PASSED: red during 5% rolled back, good build through pbh's steps with no gap, EU red rolled back alone, console fell back"
