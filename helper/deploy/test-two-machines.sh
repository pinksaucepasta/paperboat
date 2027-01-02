#!/usr/bin/env bash
# Two machines, for real (tools/ci/job.sh helper, on a throwaway CI machine): the server with its console here, and a second machine, a
# container with its own systemd and Docker, that gets only the console with one line. The name stays here until the page answers there;
# then a person opens the real console there and signs in. At the end the console comes back.
set -euo pipefail
exec </dev/null # as in test-one-machine.sh: nobody is there to confirm a new recovery key
[ -n "${CIRCLECI:-${GITHUB_ACTIONS:-}}" ] || { echo "only on a throwaway CI machine: it installs a system service" >&2; exit 2; }
root=$(cd "$(dirname "$0")/../.." && pwd) work=$(mktemp -d) commit=$(git -C "$(dirname "$0")" rev-parse HEAD)
domain=boat.example.test console=my.site.example.test storage=files.site.example.test settings=/etc/paperboat/paperboat.env state=/var/lib/paperboat-selfhost lib=/usr/local/lib/paperboat-selfhost version=2026.12.24.1
proxy=$(sed -n 's/.*echo "caddy \(caddy:2@sha256:[0-9a-f]\{64\}\)".*/\1/p' "$root/.github/workflows/release.yml")
step() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
there() { docker exec -i machine-b "$@"; }
diagnose() {
  sudo journalctl --no-pager -u paperboat-selfhost -n 80 | cut -c1-400 || true
  sudo journalctl --no-pager -t paperboat-console -t paperboat-server -n 40 | cut -c1-400 || true
  there journalctl --no-pager -n 120 | cut -c1-400 || true
  there docker ps -a || true
}
trap 'rc=$?; [ $rc -eq 0 ] || diagnose; docker rm -fv machine-b pb-test-postgres pb-test-registry >/dev/null 2>&1 || true; exit $rc' EXIT

[ -z "${GITHUB_ACTIONS:-}" ] || sudo systemctl stop egress-outbound-proxy 2>/dev/null || true # as in test-one-machine.sh

step "build pbh, the server and the console"
(cd "$root/server" && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=$version -X github.com/pinksaucepasta/paperboat/server/internal/config.DefaultReleaseBaseURL=https://get.example.test" -o "$work/server/paperboat-server" ./cmd/paperboat-server)
(cd "$root/helper" && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=$version" -o "$work/pbh" ./cmd/pbh)
printf 'FROM debian:bookworm-slim\nRUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tini && ln -s %s /etc/ssl/certs/test-ca.pem\nCOPY paperboat-server /usr/local/bin/\nENTRYPOINT ["/usr/bin/tini", "--"]\n' "$state/server/data/test-ca.crt" >"$work/server/Dockerfile" # the last test puts a CA there
docker run -d --name pb-test-registry -p 127.0.0.1:5000:5000 registry:2 >/dev/null
registry=127.0.0.1:5000/pb-test
docker build -q -t "$registry/server:1" "$work/server" >/dev/null
docker build --progress=plain -t "$registry/console:1" --build-arg PAPERBOAT_VERSION=$version --build-arg PAPERBOAT_COMMIT="$commit" -f "$root/console/deploy/Dockerfile" "$root" >"$work/build" 2>&1 ||
  { tail -n 80 "$work/build"; fail "the console's image does not build"; }
echo "FROM $proxy" | docker build -q -t "$registry/caddy:1" - >/dev/null # built, not tagged: a tag keeps upstream's digest for all platforms, which a push does not send
listed() { docker push -q "$registry/$1:1" >/dev/null && docker image inspect -f '{{range .RepoDigests}}{{println .}}{{end}}' "$registry/$1:1" | grep "^$registry/$1@"; }
caddy=$(listed caddy)
printf '{"version":"%s","images":{"server":"%s","console":"%s","caddy":"%s","admin":"%s","relay":"%s","edge":"%s"}}\n' \
  "$version" "$(listed server)" "$(listed console)" "$caddy" "$caddy" "$caddy" "$caddy" >"$work/images.json" # the last three run nowhere here
sudo install -D -m 0755 "$work/pbh" "$lib/pbh" && sudo install -m 0644 "$work/images.json" "$lib/images.json"

step "the server and its console here"
docker run -d --name pb-test-postgres -e POSTGRES_USER=paperboat -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=paperboat -p 127.0.0.1:55432:5432 postgres:17 >/dev/null
for _ in $(seq 60); do docker exec pb-test-postgres pg_isready -h 127.0.0.1 -U paperboat -q && break; sleep 1; done
sql() { docker exec pb-test-postgres psql -U paperboat -d paperboat -qAt -c "$1"; }
here=$(docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}') # where the second machine reaches this one
sudo install -d -m 0755 /etc/paperboat
sudo install -m 0600 /dev/stdin "$settings" <<SETTINGS
PAPERBOAT_PARTS=server,console
PAPERBOAT_DOMAIN=$domain
PAPERBOAT_ADDRESS=$here
PAPERBOAT_OPERATOR_EMAIL=ops@example.test
PAPERBOAT_BROWSER_LOGIN_ORIGIN=https://$console
PAPERBOAT_STORAGE_HOST=$storage
PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/2
PAPERBOAT_DATABASE_DSN=postgres://paperboat:pw@127.0.0.1:55432/paperboat?sslmode=disable
PAPERBOAT_CERTIFICATES_DNS_PROVIDER=cloudflare
PAPERBOAT_CERTIFICATES_DNS_SETTINGS={"api_token":"not-a-token"}
SETTINGS
sudo "$lib/pbh" apply --tls internal
sudo cat "$state/server/internal-ca.crt" >"$work/ca.crt"
named() { sql "select string_agg(name, ',') from paperboat.installation_machines where 'console'=any(parts) and 'console'<>all(standby)"; }
[ "$(named)" = "$(hostname)" ] || fail "the console's name is with '$(named)'"
opens() { # CA ADDRESS: the console asks the server how people sign in and shows that page
  local at; at=$(curl -fsSL --max-time 30 --cacert "$1" --resolve "$console:443:$2" -o "$work/page" -w '%{url_effective}' "https://$console/")
  [[ $at == "https://$console/login"* ]] && grep -q '<html' "$work/page" || { echo "it leads to $at" >&2; false; }
}
opens "$work/ca.crt" 127.0.0.1 || fail "the console beside the server does not open"

step "a second machine"
printf 'FROM ubuntu:24.04\nRUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus docker.io iptables ca-certificates curl socat iproute2\nCMD ["/sbin/init"]\n' | docker build -q -t pb-test-machine - >/dev/null
docker run -d --name machine-b --hostname machine-b --privileged --cgroupns=private --tmpfs /run --tmpfs /run/lock -v /var/lib/docker -v /var/lib/containerd --add-host "api.$domain:$here" pb-test-machine >/dev/null
for _ in $(seq 60); do there docker info >/dev/null 2>&1 && break; sleep 1; done
there docker info >/dev/null || fail "Docker does not run on the second machine"
address() { docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$1"; }
there systemd-run --quiet --unit=registry socat TCP-LISTEN:5000,bind=127.0.0.1,fork,reuseaddr "TCP:$(address pb-test-registry):5000"
downloaded() { there install -d "$lib"; docker cp -q "$work/pbh" "machine-b:$lib/pbh"; docker cp -q "$work/images.json" "machine-b:$lib/images.json"; }
downloaded
docker cp -q "$work/ca.crt" machine-b:/root/ca.crt
line() { # [PART]: what the admin panel's line does on the machine
  local code; code=pbm_$(head -c 32 /dev/urandom | base64 -w0 | tr '+/' '-_' | tr -d =)
  sql "insert into paperboat.installation_join_codes(code_hash,parts,created_by,expires_at) values(sha256('$code'),array['${1:-console}'],'pbh admin machine',now()+interval '1 hour')"
  printf %s "$code" | there sh -c 'umask 077; cat >/root/join'
  there "$lib/pbh" install --api "https://api.$domain" --join-file /root/join --control-ca /root/ca.crt --endpoint-host "$(address machine-b)"
}

# Every part runs, also after one that failed, so one run shows all that is wrong.
failed=""
part() { local rc; set +e; (set -e; "$1"); rc=$?; set -e; [ $rc = 0 ] || failed+=" $1"; }
browser() { curl -fsS --max-time 30 --cacert "$work/page-ca.crt" --resolve "$console:443:$(address machine-b)" -b "$work/cookies" -c "$work/cookies" -H "Origin: https://$console" -H 'Content-Type: application/json' "$@"; }

refused() {
step "a page that never gets ready leaves the name where it is"
there systemd-run --quiet --unit=taken socat TCP-LISTEN:443,fork,reuseaddr /dev/null
if line >"$work/line" 2>&1; then fail "it went on without port 443: $(cat "$work/line")"; fi
grep -q "port 443 is already used by socat" "$work/line" || fail "it does not name the port: $(cat "$work/line")"
[ "$(named)" = "$(hostname)" ] || fail "the console's name is with '$(named)'"
}
part refused
there systemctl stop taken || true

alone() {
step "the console alone on the second machine"
there "$lib/pbh" apply
[ "$(named)" = machine-b ] || fail "the console's name is with '$(named)'"
[ "$(there docker ps --format '{{.Names}}' | sed 's/.*-\(console\|proxy\).*/\1/' | sort | xargs)" = "console proxy" ] || fail "the second machine runs $(there docker ps)"
there test ! -e "$state/server.json" || fail "the second machine has a server's configuration"
there grep -q "^PAPERBOAT_CONSOLE_CLIENT_IP_KEY=." "$state/server/console.env" || fail "the second machine's pages have no key"
[ "$(there cat "$state/server/console.env")" != "$(sudo cat "$state/server/console.env")" ] || fail "both machines sign with one key"
[ "$(there stat -c %a "$state/server/console.env")" = 600 ] || fail "others can read the key"
there sh -c 'docker exec "$(docker ps -qf name=console-)" env' >"$work/there" # nobody wrote these on that machine
grep -qx PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/2 "$work/there" && grep -qx "WORKOS_REDIRECT_URI=https://$console/auth/callback" "$work/there" || fail "the console does not get its settings"
sudo sed -i 's|^PAPERBOAT_SENTRY_DSN=.*|PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/3|' "$settings"
sudo "$lib/pbh" apply && there "$lib/pbh" apply
there sh -c 'docker exec "$(docker ps -qf name=console-)" env' | grep -x PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/3 || fail "a changed setting does not reach the console"
there "$lib/pbh" doctor
there "$lib/pbh" logs console >/dev/null
}
part alone

signs_in() {
step "a person opens it and signs in"
there cat "$state/server/internal-ca.crt" >"$work/page-ca.crt"
sudo "$lib/pbh" admin link >"$work/admin-link"
token=$(grep -o 'https://[^ ]*' "$work/admin-link" | head -n1 | sed 's/.*[=#]//')
curl -fsS --cacert "$work/ca.crt" --resolve "api.$domain:443:127.0.0.1" -H "Origin: https://admin.$domain" -H 'Content-Type: application/json' \
  -d "{\"token\":\"$token\",\"name\":\"Ops\",\"password\":\"correct horse battery staple\"}" "https://api.$domain/v1/auth/links/use" >/dev/null || fail "the first admin's link does not work"
opens "$work/page-ca.crt" "$(address machine-b)" || fail "the page does not open"
browser -d '{"email":"ops@example.test","password":"correct horse battery staple"}' "https://$console/api/v1/auth/password/sign-in" | tee "$work/signed-in"; echo
grep -q '"state":"second_factor_setup"' "$work/signed-in" || fail "the password is not taken" # an admin needs a second factor
browser -d '{}' "https://$console/api/v1/auth/second-factor/setup" | jq -er .data.secret >"$work/secret"
code=$(python3 -c 'import base64,hashlib,hmac,struct,sys,time
s=sys.stdin.read().strip(); m=hmac.new(base64.b32decode(s+"="*(-len(s)%8)),struct.pack(">Q",int(time.time())//30),hashlib.sha1).digest()
o=m[-1]&15; print("%06d"%((struct.unpack(">I",m[o:o+4])[0]&0x7fffffff)%10**6))' <"$work/secret")
browser -d "{\"code\":\"$code\"}" "https://$console/api/v1/auth/second-factor/setup/confirm" >"$work/confirmed" || fail "nobody is signed in"
browser "https://$console/api/v1/me" >"$work/me" && grep -q ops@example.test "$work/me" || fail "the console does not know who signed in"
}
part signs_in

leaves() {
step "the console leaves the server's machine"
sudo sed -i 's/^PAPERBOAT_PARTS=.*/PAPERBOAT_PARTS=server/' "$settings"
sudo "$lib/pbh" apply
[ -z "$(docker ps -qf name=console-)" ] || fail "the console still runs here"
[ "$(named)" = machine-b ] || fail "the console's name is with '$(named)'"
}
part leaves

back() {
step "and comes back"
sudo sed -i 's/^PAPERBOAT_PARTS=.*/PAPERBOAT_PARTS=server,console/' "$settings"
sudo "$lib/pbh" apply
[ "$(named)" = "$(hostname)" ] || fail "the console's name is with '$(named)'"
opens "$work/ca.crt" 127.0.0.1 || fail "the console does not open here again"
}
part back

files() {
step "the file storage alone on the second machine"
ip=$(address machine-b)
echo "$ip $storage" | sudo tee -a /etc/hosts >/dev/null # the test domain has no DNS, and the server's container uses this machine's names
line storage >"$work/files" 2>&1 & joining=$!
for _ in $(seq 90); do there test -s "$state/server/internal-ca.crt" && there sh -c 'docker ps -qf name=-storage' | grep -q . && break; sleep 2; done
# Its certificate comes from its own test CA, which the server has to trust. Real ones come from a public one.
there cat "$state/server/internal-ca.crt" | sudo install -m 0600 /dev/stdin "$state/server/data/test-ca.crt" # pbh's backup takes only files nobody else reads
sudo "$lib/pbh" restart server
wait "$joining" || fail "the storage was not added: $(cat "$work/files")"
[ "$(sql "select value->>'endpoint' from paperboat.installation_settings where name='file_storage'")" = "https://$storage" ] || fail "the server keeps its files elsewhere"
there grep -q storage "$settings" || fail "the settings file there does not name it"
[ "$(sql "select count(*) from paperboat.installation_machines where 'storage'=any(parts) and name='machine-b'")" = 1 ] || fail "the list of servers does not have it"
}
part files

tracker() {
step "the error tracker alone on the second machine, with its database here"
there "$lib/pbh" uninstall --remove-data --yes >/dev/null
downloaded # uninstall takes pbh away too
sql "delete from paperboat.installation_machines where name='machine-b'"
sudo sed -i -e '/^PAPERBOAT_SENTRY_DSN=/d' -e "s|@127.0.0.1:55432/|@$(address pb-test-postgres):5432/|" "$settings" # an address both machines reach
sudo "$lib/pbh" apply
line tracker >"$work/tracker" 2>&1 || fail "the error tracker was not added: $(cat "$work/tracker")"
[ "$(sql "select count(*) from paperboat.installation_machines where 'tracker'=any(parts) and 'tracker'<>all(standby) and name='machine-b'")" = 1 ] || fail "the list of servers does not have it"
there cat "$state/server/internal-ca.crt" >"$work/tracker-ca.crt"
for _ in $(seq 60); do curl -fsS --max-time 10 --cacert "$work/tracker-ca.crt" --resolve "errors.$domain:443:$(address machine-b)" "https://errors.$domain/api/settings/" -o "$work/settings" 2>/dev/null && grep -q '"enableUserRegistration":[ ]*false' "$work/settings" && break; sleep 5; done
grep -q '"enableUserRegistration":[ ]*false' "$work/settings" || fail "the tracker does not answer there: $(cat "$work/settings")"
there "$lib/pbh" admin link | grep -q "https://errors.$domain/" || fail "no link to sign in to the tracker there"
sudo grep -q "errors.$domain" "$state/server/env" || fail "the server does not report there"
sql "delete from paperboat.installation_machines where name='machine-b'" # Remove server
for _ in $(seq 60); do sudo test -e "$state/server/data/tracker-machine.json" || break; sleep 5; done
! sudo test -e "$state/server/data/tracker-machine.json" || fail "the way into the database is still left for a machine that was removed"
}
part tracker

uninstalled() {
step "uninstall leaves nothing on the second machine"
there "$lib/pbh" uninstall --remove-data --yes >"$work/gone" && grep -q "Servers, this machine" "$work/gone" || fail "it does not say where to remove the machine"
[ -z "$(there docker ps -aq)$(there docker volume ls -q)" ] || fail "containers or volumes are still there"
there test ! -e "$state" || fail "$state is still there"
}
part uninstalled

sudo "$lib/pbh" uninstall --remove-data --yes
[ -z "$failed" ] || { echo "FAIL: parts that failed:$failed" >&2; exit 1; }
echo "two machines: PASS"
