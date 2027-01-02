#!/usr/bin/env bash
# One machine, for real (tools/ci/job.sh helper, on a throwaway CI machine): this commit's pbh and core server (without
# server/ee) are built and released to a stand-in for GitHub. The one install line fetches pbh from there, the settings file is put in
# place, and pbh apply sets the machine up with systemd and Docker, until the server answers over HTTPS. Then a changed setting, a
# refused one, two updates from a signed release feed (one that fails, one whose pbh is killed halfway, both without losing data), and
# uninstall, which must leave nothing.
# Arguments name the parts to run, all without any; CI gives each a machine of its own (helper_extras in tools/ci/job.sh):
#   lifecycle  what is described above
#   reports    everything on this machine: all seven programs' errors reach the tracker; then our own cloud's edition
#   flood      many errors at once, and a tracker that never answers: nothing of Paperboat gets slow or grows
#   moves      the owner's own tracker and back, back in time, and the backup on a new machine
set -euo pipefail
exec </dev/null # as a script of a release does: nobody is there to confirm a new recovery key
[ -n "${CIRCLECI:-${GITHUB_ACTIONS:-}}" ] || { echo "only on a throwaway CI machine: it installs a system service" >&2; exit 2; }
root=$(cd "$(dirname "$0")/../.." && pwd) work=$(mktemp -d)
domain=boat.example.test other=site.example.test settings=/etc/paperboat/paperboat.env state=/var/lib/paperboat-selfhost
proxy=$(sed -n 's/.*echo "caddy \(caddy:2@sha256:[0-9a-f]\{64\}\)".*/\1/p' "$root/.github/workflows/release.yml")
[ -n "$proxy" ] || { echo "release.yml names no caddy image" >&2; exit 2; }
parts=" ${*:-lifecycle reports flood moves} "
has() { [[ $parts == *" $1 "* ]]; }
step() { printf '\n== %s\n' "$*"; }
fail() { echo "FAIL: $*" >&2; exit 1; }
diagnose() {
  sudo journalctl --no-pager -u paperboat-selfhost -u paperboat-selfhost-update -n 160 | cut -c1-400 || true
  for c in $(docker ps -aq); do docker inspect -f '--- {{.Name}} {{.State.Status}}' "$c"; done || true
  sudo journalctl --no-pager -t paperboat-server -t paperboat-proxy -n 60 | cut -c1-400 || true
}
# After a failure nothing stays either: the test with two machines runs next on this one.
trap 'rc=$?; [ $rc -eq 0 ] || { [ -n "$failed" ] || diagnose; sudo timeout 300 pbh uninstall --remove-data --yes >/dev/null 2>&1 || true; }; [ -z "${usual:-}" ] || printf "nameserver %s\n" ${usual//;/} | sudo tee /etc/resolv.conf >/dev/null; docker rm -f pb-test-shop pb-test-postgres pb-test-registry pb-test-ca pb-test-dns >/dev/null 2>&1 || true; jobs -p | xargs -r kill 2>/dev/null || true; exit $rc' EXIT
# A part that failed does not stop the next ones, so one run shows all that is wrong.
failed=""
part() { local rc; set +e; (set -e; "$1"); rc=$?; set -e; [ $rc = 0 ] || { failed+=" $1"; diagnose; }; }
answers() { # over HTTPS on this machine's port 443, with the certificate checked
  local ca=$state/server/internal-ca.crt
  sudo test -f "$ca" || ca=/etc/ssl/certs/ca-certificates.crt # with --tls acme, as every visitor
  sudo curl -fsS --max-time 10 --cacert "$ca" --resolve "api.$domain:443:127.0.0.1" "https://api.$domain/healthz" >/dev/null
}

# Some of GitHub's machines come with a program of their own on port 443, which the proxy of the installation needs.
[ -z "${GITHUB_ACTIONS:-}" ] || sudo systemctl stop egress-outbound-proxy 2>/dev/null || true

step "a stand-in for Let's Encrypt, which only takes proof over DNS"
here=$(hostname -I | cut -d' ' -f1) acme=acme-v02.api.letsencrypt.org
printf '{\n\tskip_install_trust\n}\n%s {\n\ttls internal\n\troute {\n\t\trewrite /directory /acme/local/directory\n\t\tacme_server {\n\t\t\tchallenges dns-01\n\t\t\tresolvers %s:53\n\t\t}\n\t}\n}\n' "$acme" "$here" >"$work/ca.conf"
docker run -d --name pb-test-ca --dns "$here" -v "$work/ca.conf:/etc/caddy/Caddyfile:ro" "$proxy" >/dev/null
for _ in $(seq 30); do docker cp pb-test-ca:/data/caddy/pki/authorities/local/root.crt "$work/ca.crt" >/dev/null 2>&1 && break; sleep 1; done
sudo install -m 0644 "$work/ca.crt" /usr/local/share/ca-certificates/pb-test-ca.crt
sudo update-ca-certificates >/dev/null
trusting() { # IMAGE NAME: the same image as NAME, trusting that authority as it does the real one
  mkdir -p "$work/trust"; cp /etc/ssl/certs/ca-certificates.crt "$work/trust/"
  printf 'FROM %s\nCOPY --chmod=0644 ca-certificates.crt /etc/ssl/certs/ca-certificates.crt\n' "$1" >"$work/trust/Dockerfile"
  docker build -q -t "$2" "$work/trust" >/dev/null
}

step "the owner's own DNS"
# A name server that takes updates with a key (RFC 2136) and asks the machine's usual ones for everything else. www and the SPF text are the
# owner's records.
dns_key=$(openssl rand -base64 32)
usual=$(awk '$1 == "nameserver" && $2 !~ /:|^127\./ { print $2 ";" }' /run/systemd/resolve/resolv.conf /etc/resolv.conf 2>/dev/null | sort -u | tr '\n' ' ')
mkdir -p "$work/dns"
cat >"$work/dns/named.conf" <<NAMED
key "paperboat" { algorithm hmac-sha256; secret "$dns_key"; };
options { directory "/zone"; listen-on { $here; }; listen-on-v6 { none; }; recursion yes; allow-recursion { any; }; allow-query { any; };
  forwarders { ${usual:-8.8.8.8;} }; forward only; dnssec-validation no; };
zone "$domain" { type primary; file "/zone/zone"; allow-update { key paperboat; }; allow-transfer { key paperboat; }; };
zone "$other" { type primary; file "/zone/other"; allow-update { key paperboat; }; allow-transfer { key paperboat; }; };
NAMED
cat >"$work/dns/zone" <<ZONE
\$ORIGIN $domain.
\$TTL 60
@ IN SOA ns hostmaster 1 3600 600 86400 5
@ IN NS ns
@ IN TXT "v=spf1 -all"
ns IN A $here
www IN A 198.51.100.9
ZONE
sed "s/$domain/$other/" "$work/dns/zone" >"$work/dns/other"
chmod -R a+rwX "$work/dns" # the name server runs as its own user
docker run -d --name pb-test-dns --network host -v "$work/dns:/zone" --entrypoint named internetsystemsconsortium/bind9:9.20 -g -u bind -c /zone/named.conf >/dev/null
record() { docker exec pb-test-dns dig +short +time=2 +tries=1 "@$here" "${2:-A}" "$1" | sort | tr '\n' ' ' | sed 's/ $//'; }
until_record() { # NAME ADDRESS WHAT
  for _ in $(seq 90); do [ "$(record "$1.$domain")" = "$2" ] && return; sleep 1; done
  fail "$3: $1.$domain is '$(record "$1.$domain")', not '$2'"
}
for _ in $(seq 30); do [ "$(record "www.$domain")" = 198.51.100.9 ] && break; sleep 1; done
sudo rm -f /etc/resolv.conf
echo "nameserver $here" | sudo tee /etc/resolv.conf >/dev/null
getent hosts github.com >/dev/null || fail "the name server does not answer for others: $(docker logs pb-test-dns 2>&1 | tail -20)"

step "build pbh and the core server"
# v1 is installed; v2 has a server that does not start; v3 is good.
v1=2026.12.24.1 v2=2026.12.24.2 v3=2026.12.24.3 shared=github.com/pinksaucepasta/paperboat/shared server=github.com/pinksaucepasta/paperboat/server
for v in "$v1" "$v3"; do
  mkdir -p "$work/$v"
  (cd "$root/server" && CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X $shared/buildinfo.Version=$v -X $server/internal/config.DefaultReleaseBaseURL=https://get.example.test" -o "$work/$v/paperboat-server" ./cmd/paperboat-server)
  printf 'FROM debian:bookworm-slim\nRUN apt-get update && apt-get install -y --no-install-recommends ca-certificates tini\nCOPY paperboat-server /usr/local/bin/\nENTRYPOINT ["/usr/bin/tini", "--"]\n' >"$work/$v/Dockerfile"
done
# The certificate of the registry and of the release feed, which this machine trusts.
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=localhost -addext subjectAltName=DNS:localhost,IP:127.0.0.1 -keyout "$work/tls.key" -out "$work/tls.crt" 2>/dev/null
sudo cp "$work/tls.crt" /usr/local/share/ca-certificates/pb-test-one-machine.crt && sudo update-ca-certificates >/dev/null
# A registry that asks for a login, as a private image's does; an image has a digest once a registry holds it.
docker run --rm --entrypoint htpasswd httpd:2 -Bbn reader registry-token >"$work/htpasswd"
docker run -d --name pb-test-registry -p 127.0.0.1:5000:5000 -v "$work/htpasswd:/htpasswd:ro" -v "$work/tls.crt:/tls.crt:ro" -v "$work/tls.key:/tls.key:ro" \
  -e REGISTRY_HTTP_TLS_CERTIFICATE=/tls.crt -e REGISTRY_HTTP_TLS_KEY=/tls.key -e REGISTRY_AUTH=htpasswd \
  -e REGISTRY_AUTH_HTPASSWD_REALM=test -e REGISTRY_AUTH_HTPASSWD_PATH=/htpasswd registry:2 >/dev/null
registry=127.0.0.1:5000/pb-test image=$registry/server
mkdir -p "$work/hosted" # our own cloud's edition
(cd "$root/server" && CGO_ENABLED=0 go build -trimpath \
  -ldflags "-X $shared/buildinfo.Version=$v1 -X $server/internal/config.DefaultReleaseBaseURL=https://get.$other" -o "$work/hosted/paperboat-server" ./ee/cmd/paperboat-server)
cp "$work/$v1/Dockerfile" "$work/hosted/"
for role in relay edge; do
  mkdir -p "$work/$role"
  (cd "$root/$role" && CGO_ENABLED=0 go build -trimpath -ldflags "-X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=2026.12.24.1 -X github.com/pinksaucepasta/paperboat/shared/buildinfo.Commit=$(git rev-parse HEAD)" -o "$work/$role/paperboat-$role" "./cmd/paperboat-$role")
  # the published image's last stage around the binary that was just built
  sed -n '/ AS runtime$/,$p' "$root/$role/deploy/Dockerfile" | sed -E '/licenses\.txt/d; s#^COPY --from=[a-z-]+ /out/#COPY #' >"$work/$role/Dockerfile"
  docker build -q -t "$registry/$role:1" --build-arg PAPERBOAT_VERSION=2026.12.24.1 --build-arg PAPERBOAT_COMMIT="$(git rev-parse HEAD)" "$work/$role" >/dev/null
  trusting "$registry/$role:1" "$registry/$role:1"
done
trusting "$proxy" "$registry/caddy:1"
for page in console:1 console:2 admin:1; do # stand-ins: they answer like the real pages' first request
  printf 'FROM %s\nCMD ["sh", "-c", "exec caddy respond --listen 127.0.0.1:$PORT page-%s"]\n' "$proxy" "$page" | docker build -q -t "$registry/$page" - >/dev/null
done
command -v nft >/dev/null || sudo apt-get install -y -q nftables >/dev/null
docker build -q -t "$image:1" "$work/$v1" >/dev/null
docker build -q -t "$registry/server-ee:1" "$work/hosted" >/dev/null
trusting "$registry/server-ee:1" "$registry/server-ee:1"
docker build -q -t "$image:2" --label second=image "$work/$v1" >/dev/null # another image, so another digest
docker build -q -t "$image:$v3" "$work/$v3" >/dev/null
for tag in 1 2 "$v3"; do trusting "$image:$tag" "$image:$tag"; done # it asks that authority for the certificates
printf 'FROM %s\nRUN mv /usr/local/bin/paperboat-server /usr/local/bin/real && printf "#!/bin/sh\\n[ \\$1 = serve ] && { echo this version does not start; exit 1; }\\nexec /usr/local/bin/real \\"\\$@\\"\\n" >/usr/local/bin/paperboat-server && chmod 755 /usr/local/bin/paperboat-server\n' "$image:$v3" |
  docker build -q -t "$image:$v2" - >/dev/null
for _ in $(seq 30); do curl -fsS -u reader:registry-token -o /dev/null https://127.0.0.1:5000/v2/ && break; sleep 1; done
docker login -u reader --password-stdin 127.0.0.1:5000 <<<registry-token >/dev/null 2>&1
docker push -q "$image:1" >/dev/null
docker push -q "$registry/server-ee:1" >/dev/null
docker push -q "$image:2" >/dev/null
docker push -q "$image:$v2" >/dev/null
docker push -q "$image:$v3" >/dev/null
docker push -q "$registry/relay:1" >/dev/null
docker push -q "$registry/edge:1" >/dev/null
docker push -q "$registry/console:1" >/dev/null
docker push -q "$registry/admin:1" >/dev/null
docker push -q "$registry/caddy:1" >/dev/null
docker logout 127.0.0.1:5000 >/dev/null
second=$image:2@$(docker image inspect -f '{{index .RepoDigests 0}}' "$image:2" | sed 's/.*@//')
listed() { echo "$registry/$1:$2@$(docker image inspect -f '{{index .RepoDigests 0}}' "$registry/$1:$2" | sed 's/.*@//')"; }
images() { # VERSION SERVER_TAG
  printf '{"version":"%s","images":{"server":"%s","relay":"%s","edge":"%s","console":"%s","admin":"%s","caddy":"%s","server-ee":"%s"}}\n' "$1" "$(listed server "$2")" "$(listed relay 1)" "$(listed edge 1)" "$(listed console 1)" "$(listed admin 1)" "$(listed caddy 1)" "$(listed server-ee 1)"
}
images "$v1" 1 >"$work/images.json"
mkdir -p "$work/$v2"
images "$v2" "$v2" >"$work/$v2/images.json"
images "$v3" "$v3" >"$work/$v3/images.json"
docker rmi -f "$image:1" "$image:2" "$image:$v2" "$image:$v3" >/dev/null # so pbh has to fetch them; relay and edge are public images, which need no login
# The signed release feed: the release's own tools and checks, with a throwaway root (the e2etest build).
feed=localhost:8444 repository=example/paperboat
export PAPERBOAT_TUF_CI=1 PAPERBOAT_GITHUB_REPOSITORY=$repository
(cd "$root/cli" && go build -tags e2etest -ldflags "-X $shared/releaseindex.e2eDownloadHost=$feed" -o "$work/tuf" ./tools/tuf-repository)
"$work/tuf" e2e-root -out "$work/keys"
mkdir -p "$work/feed"
PAPERBOAT_TUF_ONLINE_KEY=$(cat "$work/keys/online.key") && export PAPERBOAT_TUF_ONLINE_KEY
"$work/tuf" init -repository "$work/feed/tuf" -trusted-root "$work/keys/root.json"
pbh_of() { # VERSION OUT [RELEASE HOST]
  (cd "$root/helper" && CGO_ENABLED=0 go build -trimpath -tags e2etest -ldflags "-X github.com/pinksaucepasta/paperboat/shared/buildinfo.Version=$1 -X main.defaultReleaseURL=https://${3:-$feed}/tuf \
    -X $shared/releaseindex.e2eDownloadHost=$feed -X $shared/tufroot.e2eRoot=$(base64 -w0 <"$work/keys/root.json")" -o "$2" ./cmd/pbh)
}
release() { # VERSION: signs it as the newest release
  local packages=$work/feed/$repository/releases/download/selfhost-$1
  mkdir -p "$packages"
  pbh_of "$1" "$work/$1/pbh"
  tar -C "$work/$1" -czf "$packages/paperboat-selfhost-linux-amd64.tar.gz" pbh images.json
  cp "$packages/paperboat-selfhost-linux-amd64.tar.gz" "$packages/paperboat-selfhost-linux-arm64.tar.gz"
  "$work/tuf" add-selfhost -repository "$work/feed/tuf" -version "$1" -artifacts "$packages" -channel next
}
pbh_of "$v1" "$work/pbh"

step "release it to a stand-in for GitHub"
site=$work/site; mkdir "$site"
case $(uname -m) in x86_64) arch=amd64 ;; *) arch=arm64 ;; esac
tar -czf "$site/paperboat-selfhost-linux-$arch.tar.gz" -C "$work" pbh images.json
# A throwaway key stands in for the release key: the installer is a copy that embeds its public half.
ssh-keygen -q -t ed25519 -N '' -f "$work/signkey"
sed "s|^allowed_signers=.*|allowed_signers='paperboat-release namespaces=\"paperboat-release\" $(cut -d' ' -f1,2 "$work/signkey.pub")'|" "$root/helper/deploy/install.sh" >"$site/selfhost"
sh "$root/cli/tools/sign-release-assets.sh" "$site" "selfhost-$v1" "$work/signkey" "$site/selfhost"
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=origin -addext subjectAltName=DNS:github.com,DNS:get.example.test -keyout "$work/origin.key" -out "$work/origin.crt" 2>/dev/null
cat >"$work/origin.py" <<'ORIGIN'
import http.server, ssl, sys
class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args): super().__init__(*args, directory=sys.argv[1])
    def translate_path(self, path): return super().translate_path("/" + path.rsplit("/", 1)[-1])
server = http.server.ThreadingHTTPServer(("127.0.0.1", 8443), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(sys.argv[2] + ".crt", sys.argv[2] + ".key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
ORIGIN
python3 -I "$work/origin.py" "$site" "$work/origin" >"$work/origin.log" 2>&1 &
printf 'connect-to = "%s:443:127.0.0.1:8443"\n' github.com get.example.test >~/.curlrc
printf 'cacert = "%s"\n' "$work/origin.crt" >>~/.curlrc
export PB_REPO=example/paperboat PB_VERSION=$v1
line='curl -fsSL https://get.example.test/selfhost | sh'
for _ in $(seq 20); do curl -fsS -o /dev/null https://get.example.test/selfhost 2>/dev/null && break; sleep 0.5; done
install_line() { # on a machine without a terminal
  setsid sh -c "$line" </dev/null >"$work/line" 2>&1 || { cat "$work/line"; fail "the install command"; }
  grep -q "pbh setup" "$work/line" || fail "it does not say how setup starts: $(cat "$work/line")"
}
asked() { # TEXT: the line on a terminal shows TEXT; then Esc
  python3 - "$line" "$1" <<'TERMINAL' >"$work/line" 2>&1 || { cat "$work/line"; fail "the install command does not ask '$1'"; }
import fcntl, os, pty, select, struct, sys, termios, time
line, want = sys.argv[1:]
pid, terminal = pty.fork()
if pid == 0: os.execvpe("sh", ["sh", "-c", line], {**os.environ, "TERM": "xterm"})
fcntl.ioctl(terminal, termios.TIOCSWINSZ, struct.pack("HHHH", 40, 160, 0, 0))
shown, found, end = b"", False, time.monotonic() + 300
while time.monotonic() < end:
    if select.select([terminal], [], [], 1)[0]:
        try: part = os.read(terminal, 65536)
        except OSError: break
        if not part: break
        shown += part
    if want.encode() in shown and not found:
        found = True; time.sleep(1); os.write(terminal, b"\x1b")
else: os.kill(pid, 9)
os.waitpid(pid, 0)
print(shown.decode(errors="replace"))
sys.exit(0 if found and b"Nothing was changed" in shown else 1)
TERMINAL
}

sites=/etc/paperboat/sites # other websites of the owner
docker run -d --name pb-test-shop --network host "$proxy" caddy respond --listen 127.0.0.1:8099 shop >/dev/null
site() { printf '%s {\n\treverse_proxy 127.0.0.1:8099\n}\n' "$1" | sudo tee "$sites/$2.caddy" >/dev/null; } # NAME FILE
running() { docker ps -q --filter ancestor="$registry/relay:1" --filter ancestor="$registry/edge:1" | sort; }

lifecycle() {
step "the install command on an empty machine asks what to set up"
asked "What do you want to do?"
[ -x /usr/local/bin/pbh ] && [ ! -e "$settings" ] && ! systemctl cat paperboat-selfhost >/dev/null 2>&1 || fail "a setup that was left changed more than pbh"

step "the command again goes on with a setup that was not finished"
sudo install -d -m 0755 /etc/paperboat
echo "PAPERBOAT_PARTS=server,console" | sudo install -m 0600 /dev/stdin "$settings"
asked "Which domain should Paperboat use?"
sudo rm -r /etc/paperboat

step "the command without a terminal"
install_line

step "a database"
docker run -d --name pb-test-postgres -e POSTGRES_USER=paperboat -e POSTGRES_PASSWORD=pw -e POSTGRES_DB=paperboat -p 127.0.0.1:55432:5432 postgres:17 >/dev/null
for _ in $(seq 60); do docker exec pb-test-postgres pg_isready -h 127.0.0.1 -U paperboat -q && break; sleep 1; done

step "the settings file"
sudo install -d -m 0755 /etc/paperboat
required='PAPERBOAT_CERTIFICATES_DNS_PROVIDER=rfc2136
PAPERBOAT_CERTIFICATES_DNS_SETTINGS={"server":"'$here:53'","key_name":"paperboat","key_alg":"hmac-sha256","key":"'$dns_key'"}' # the server does not start without them
sudo install -m 0600 /dev/stdin "$settings" <<SETTINGS
# my Paperboat
PAPERBOAT_PARTS=server
PAPERBOAT_SERVER_IMAGE=$image
PAPERBOAT_REGISTRY_USER=reader
PAPERBOAT_REGISTRY_TOKEN=wrong
PAPERBOAT_DOMAIN=$domain
PAPERBOAT_ADDRESS=$(hostname -I | cut -d' ' -f1)
PAPERBOAT_OPERATOR_EMAIL=ops@example.test
PAPERBOAT_DATABASE_DSN=postgres://paperboat:pw@127.0.0.1:55432/paperboat?sslmode=disable
$required
SETTINGS

step "a refused registry login changes nothing"
if pbh apply 2>"$work/refused"; then fail "the image was fetched with a wrong login"; fi
grep -q PAPERBOAT_REGISTRY_TOKEN "$work/refused" || fail "the refusal does not name the login: $(cat "$work/refused")"
[ ! -e "$state" ] || fail "a refused login made $state"
sudo sed -i 's/^PAPERBOAT_REGISTRY_TOKEN=.*/PAPERBOAT_REGISTRY_TOKEN=registry-token/' "$settings"

step "pbh apply --check changes nothing"
pbh apply --check
[ ! -e "$state" ] || fail "--check made $state"

step "pbh apply, which takes nothing from the shell"
sudo env HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 PAPERBOAT_ROUTE='no route!' PAPERBOAT_SENTRY_ENABLED=perhaps PAPERBOAT_LOG_MAX_SIZE=nonsense pbh apply --tls internal
answers || fail "the server does not answer"
docker inspect -f '{{json .Config.Env}}' "$(docker ps -qf name=server-)" | grep -qF -e postgres:// -e "$dns_key" -e secret-key-value && fail "a secret is in the container's environment"

sudo grep -qs 127.0.0.1:5000 /root/.docker/config.json && fail "the registry login is in the machine's Docker login"

step "pbh apply again changes nothing"
before=$(docker ps -qf name=server-)
pbh apply
[ "$(docker ps -qf name=server-)" = "$before" ] || fail "an apply without a change replaced the server"

step "an image named by its tag is refused"
if pbh apply --force --server-image "$image:2" 2>"$work/refused"; then fail "a tag was accepted"; fi
grep -q sha256 "$work/refused" || fail "the refusal does not say what to give: $(cat "$work/refused")"

step "the install command leaves a Paperboat that runs alone"
began=$(systemctl show -p ActiveEnterTimestampMonotonic paperboat-selfhost)
if sh -c "$line" >"$work/line" 2>&1; then fail "the install command went on: $(cat "$work/line")"; fi
grep -q "pbh update" "$work/line" || fail "it does not name the command for a newer version: $(cat "$work/line")"
[ "$(systemctl show -p ActiveEnterTimestampMonotonic paperboat-selfhost)" = "$began" ] || fail "the install command restarted the service"

step "a changed setting rolls out beside the serving server"
echo "PAPERBOAT_MAIL_SITE_URL=https://site.example.test" | sudo tee -a "$settings" >/dev/null
pbh apply --force --server-image "$second"
answers || fail "the server does not answer after the change"
[ "$(docker ps -qf name=server-)" != "$before" ] || fail "the change did not reach the server"

step "a typo is refused and the server serves on"
echo "PAPERBOAT_TYPO=1" | sudo tee -a "$settings" >/dev/null
if pbh apply 2>"$work/refused"; then fail "a name nobody knows was accepted"; fi
grep -q PAPERBOAT_TYPO "$work/refused" || fail "the refusal does not name it: $(cat "$work/refused")"
answers || fail "a refused apply stopped the server"

step "the console and the admin panel"
page() { sudo curl -fsS --max-time 10 --cacert "$state/server/internal-ca.crt" --resolve "$1.$domain:443:127.0.0.1" "https://$1.$domain/"; }
sudo sed -i '/PAPERBOAT_TYPO/d; s/^PAPERBOAT_PARTS=.*/PAPERBOAT_PARTS=server,console,admin/' "$settings"
pbh apply --force --server-image "$second"
[ "$(page app)" = page-console:1 ] && [ "$(page admin)" = page-admin:1 ] || fail "app. shows '$(page app)' and admin. shows '$(page admin)'"
admin=$(docker ps -qf name=admin-)
pbh apply --force --server-image "$second" --console-image "$(docker image inspect -f '{{.Id}}' "$registry/console:2")" # an image that no registry has
[ "$(page app)" = page-console:2 ] || fail "the new console does not show: $(page app)"
[ "$(docker ps -qf name=console- | wc -l)" = 1 ] || fail "the previous console still runs"
[ "$(docker ps -qf name=admin-)" = "$admin" ] || fail "a new console replaced the admin panel"

step "other websites of the owner share port 443"
[ "$(sudo stat -c '%a %U' "$sites")" = "700 root" ] || fail "the folder is $(sudo stat -c '%a %U' "$sites")"
shop() { sudo curl -fsS --max-time 10 --cacert "$state/server/internal-ca.crt" --resolve "shop.$other:443:127.0.0.1" "https://shop.$other/"; }
proxy_id=$(docker ps -qf name=-proxy)
site "shop.$other" shop
pbh apply --force --server-image "$second" --console-image "$(docker image inspect -f '{{.Id}}' "$registry/console:2")"
[ "$(shop)" = shop ] && answers || fail "the owner's website and the server do not both answer"
[ "$(docker ps -qf name=-proxy)" = "$proxy_id" ] || fail "a new website restarted the proxy"
refused() { # WHAT: apply refuses with this in its words, and everything that ran still does
  if pbh apply --force --server-image "$second" 2>"$work/refused"; then fail "it was accepted: $1"; fi
  grep -q "$sites/bad.caddy: .*$1" "$work/refused" || fail "the refusal does not say '$1': $(cat "$work/refused")"
  [ "$(shop)" = shop ] && answers || fail "a refused website stopped something"
}
printf 'nonsense.example.test {\n\tno_such_directive\n}\n' | sudo tee "$sites/bad.caddy" >/dev/null
refused "line 2.*no_such_directive"
sudo systemctl restart paperboat-selfhost # an edit nobody applied changes nothing, whatever it is
for _ in $(seq 60); do answers && [ "$(shop)" = shop ] && break; sleep 1; done
[ "$(shop)" = shop ] || fail "an edit that was not applied took a website away"
site "api.$domain" bad; refused "Paperboat itself uses the name api.$domain"
site "https://api.$domain:443" bad; refused "Paperboat itself uses the name api.$domain"
site "shop.$other" bad; if pbh apply --force --server-image "$second" 2>"$work/refused"; then fail "one name in two files was accepted"; fi
site "http://plain.$other" bad; refused "write only the name of the website"
site "plain.$other:8443" bad; refused "write only the name of the website"
site "*.$other" bad; refused "is not a whole name"
sudo rm "$sites/bad.caddy"

step "an update that fails goes back, and nothing is lost"
python3 - "$work" 8444 >"$work/feed.log" 2>&1 <<'PY' &
import functools, http.server, ssl, sys
work, port = sys.argv[1], int(sys.argv[2])
server = http.server.ThreadingHTTPServer(("127.0.0.1", port), functools.partial(http.server.SimpleHTTPRequestHandler, directory=work + "/feed"))
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(work + "/tls.crt", work + "/tls.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PY
printf 'PAPERBOAT_RELEASE_CHANNEL=next\nPAPERBOAT_UPGRADE_HOLD=5s\nPAPERBOAT_UPGRADE_STEPS=50\n' | sudo tee -a "$settings" >/dev/null
pbh apply --force
sql() { docker exec pb-test-postgres psql -U paperboat -d paperboat -qAt -c "$1"; }
serves() { sudo curl -fsS --max-time 10 --cacert "$state/server/internal-ca.crt" --resolve "api.$domain:443:127.0.0.1" "https://api.$domain/v1/server-version" | python3 -c 'import json,sys; print(json.load(sys.stdin)["data"]["version"])'; }
runs() { # VERSION: the server, pbh and the image list are all of it, nothing is halfway, and what was written before is there
  [ "$(serves)" = "$1" ] || fail "the server is $(serves), want $1"
  pbh version | grep -qF "$1" || fail "pbh is $(pbh version), want $1"
  sudo grep -qF "\"$1\"" /usr/local/lib/paperboat-selfhost/images.json || fail "the image list is not of $1"
  sudo test ! -e "$state/update/previous/update.json" || fail "the update is still halfway"
  [ "$(docker ps -qf name=server- | wc -l)" = 1 ] || fail "two servers run: $(docker ps)"
  [ "$(sql 'SELECT count(*) FROM kept')" = 1000 ] || fail "data was lost"
}
sql 'CREATE TABLE kept AS SELECT generate_series(1,1000) AS n'
runs "$v1"
release "$v2"
if pbh update --yes --to "$v2"; then fail "a server that does not start was accepted"; fi
runs "$v1"
[ "$(sql "SELECT state FROM paperboat.installation_updates WHERE version='$v2'")" = failed ] || fail "the server does not say that the update failed: $(sql 'SELECT version,state FROM paperboat.installation_updates')"

step "an update whose pbh is killed halfway is finished"
release "$v3"
pbh update --yes --to "$v3" >"$work/update.log" 2>&1 & # it only follows the server's update
for _ in $(seq 600); do cmp -s "$work/$v3/pbh" /usr/local/lib/paperboat-selfhost/pbh && break; sleep 0.5; done
sudo test -e "$state/update/previous/update.json" || fail "nothing says that an update is halfway: $(cat "$work/update.log")"
sudo systemctl kill -s KILL paperboat-selfhost-update.service paperboat-selfhost.service
for _ in $(seq 300); do [ "$(sql "SELECT state FROM paperboat.installation_updates WHERE version='$v3'")" = "done" ] && break; sleep 2; done
[ "$(sql "SELECT state FROM paperboat.installation_updates WHERE version='$v3'")" = "done" ] || fail "the update did not end: $(sql 'SELECT part,state,message FROM paperboat.installation_update_steps'); $(cat "$work/update.log")"
runs "$v3"
[ "$(page app)" = page-console:1 ] || fail "the console does not answer after the update"
[ "$(shop)" = shop ] || fail "the owner's website does not answer after the update"

step "a node beside the server"
sudo sed -i 's/^PAPERBOAT_PARTS=.*/PAPERBOAT_PARTS=server,console,admin,node/' "$settings"
printf 'PAPERBOAT_REGION_NAME=Frankfurt\nPAPERBOAT_REGION_ID=frankfurt\nPAPERBOAT_NODE_ID=frankfurt-1\n' | sudo tee -a "$settings" >/dev/null
pbh apply --force
answers || fail "the server does not answer behind the edge"
[ "$(page app)" = page-console:1 ] || fail "the console does not answer behind the edge"
[ "$(shop)" = shop ] || fail "the owner's website does not answer behind the edge"
[ -n "$(sudo ss -Hltnp 'sport = :443' | grep paperboat-edge)" ] || fail "port 443 is not the edge's: $(sudo ss -ltnp 'sport = :443')"
nodes=$(running)
[ "$(echo "$nodes" | wc -w)" = 2 ] || fail "relay and edge do not both run"
pbh apply
[ "$(running)" = "$nodes" ] || fail "an apply without a change replaced the node"

step "every DNS record is made, and the owner's are left alone"
for name in api app admin any.tunnel any.runtime; do until_record "$name" "$here" "no record was made by hand"; done
node_name=$(sql "SELECT DISTINCT n.endpoint_host FROM paperboat.control_tunnel_nodes n JOIN paperboat.selfhost_installations i ON i.node_id=n.id WHERE i.state='active' AND i.scope_kind='global'")
case $node_name in *".$domain") until_record "${node_name%".$domain"}" "$here" "the node's own name" ;; *) fail "the node is known as '$node_name', not by a name" ;; esac
[ "$(record "www.$domain")" = 198.51.100.9 ] && [ "$(record "$domain" TXT)" = '"v=spf1 -all"' ] || fail "a record of the owner changed"
pbh doctor | tee "$work/doctor" || true
grep -q "ok   api.$domain leads to $here" "$work/doctor" || fail "pbh doctor does not check the names"

step "an office behind one address"
# 600 people hold a connection to the console at once, from a network of their own that counts as public.
sudo ip netns add office
sudo ip link add office0 type veth peer name desk0 netns office
sudo ip addr add 10.77.0.1/24 dev office0
sudo ip link set office0 up
sudo ip netns exec office sh -c 'ip addr add 10.77.0.2/24 dev desk0 && ip link set desk0 up'
sudo sed 's/iifname != { /&"office0", /' "$state/edge-guard.nft" | sudo nft -f -
sudo ip netns exec office python3 - "app.$domain" "$state/server/internal-ca.crt" <<'OFFICE' || fail "an office behind one address does not reach the console"
import concurrent.futures, socket, ssl, sys, time
name, ca = sys.argv[1:]
context = ssl.create_default_context(cafile=ca)
def ask(conn):
    conn.sendall(f"GET / HTTP/1.1\r\nHost: {name}\r\n\r\n".encode())
    if not conn.recv(4096).startswith(b"HTTP/1.1 200"): raise OSError("no page")
    return conn
def come(_):
    end = time.monotonic() + 90
    while True: # the edge takes 20 new ones a second from one address, a browser tries again
        try: return ask(context.wrap_socket(socket.create_connection(("10.77.0.1", 443), 10), server_hostname=name))
        except OSError:
            if time.monotonic() > end: raise
            time.sleep(1)
with concurrent.futures.ThreadPoolExecutor(40) as pool:
    people = list(pool.map(come, range(600)))
    list(pool.map(ask, people))
print(len(people), "connections from one address, all answered")
OFFICE
sudo ip link del office0
sudo ip netns del office

step "maintenance, also without the database"
state_of() { sudo curl -sS -o /dev/null -w '%{http_code}' --max-time 10 --cacert "$state/server/internal-ca.crt" --resolve "api.$domain:443:127.0.0.1" "https://api.$domain/v1/me"; }
until_state() { for _ in $(seq 20); do [ "$(state_of)" = "$1" ] && return; sleep 1; done; fail "$2: the server answers $(state_of), not $1"; }
until_state 401 "before maintenance"
pbh maintenance on --text "We move." --until 2h | grep -q "pbh maintenance off" || fail "the command to end it is not named"
until_state 503 "maintenance on"
pbh maintenance status | grep -q "We move." || fail "the status does not show the text"
pbh maintenance off
until_state 401 "maintenance off"
docker stop pb-test-postgres >/dev/null
pbh maintenance on | grep -q "this machine only" || fail "without the database it does not say that only this machine is in maintenance"
until_state 503 "maintenance by the file"
docker start pb-test-postgres >/dev/null
for _ in $(seq 60); do docker exec pb-test-postgres pg_isready -h 127.0.0.1 -U paperboat -q && break; sleep 1; done
pbh maintenance off
until_state 401 "maintenance off after the file"

step "uninstall leaves nothing"
pbh uninstall --remove-data --yes >"$work/gone"
grep -q "stay in $sites" "$work/gone" && sudo test -e "$sites/shop.caddy" || fail "the owner's own file is not left alone: $(cat "$work/gone")"
sudo rm -r "$sites"
for path in "$state" "$settings" /usr/local/lib/paperboat-selfhost /usr/local/bin/pbh /etc/systemd/system/paperboat-selfhost.service; do
  sudo test ! -e "$path" || fail "$path is still there"
done
[ -z "$(docker ps -aqf name=paperboat-pbh-)$(docker volume ls -qf name=paperboat-pbh-)" ] || fail "containers or volumes are still there"
[ ! -e /var/lib/paperboat/backup ] || sudo test ! -e /var/lib/paperboat/backup/keys.json || fail "the backup keys are still there"
}
if has lifecycle; then
  part lifecycle
  [ -z "$failed" ] || { sudo pbh uninstall --remove-data --yes >/dev/null 2>&1 || true; sudo rm -rf /etc/paperboat; }
fi
[ "$parts" != " lifecycle " ] || { [ -z "$failed" ] || exit 1; echo "one machine: PASS"; exit 0; }

# From here on pbh runs the database too, backs it up, takes it back in time, and brings it back on a machine that has nothing.
sql() { sudo runuser -u postgres -- psql -X -Atq -v ON_ERROR_STOP=1 -p "$(pg_lsclusters -h | awk '$2 == "paperboat" { print $3 }')" -d paperboat -c "$1"; }
people() { sql "select string_agg(id, ',' order by id) from paperboat.users where id like 'test-%'"; }
person() { sql "insert into paperboat.users(id, workos_subject, primary_email, status) values ('$1', 'sub_$1', '$1@example.test', 'active')"; }
sudo mkdir -p /srv/pb-backups
printf 'PAPERBOAT_BACKUP_TO_TYPE=disk\nPAPERBOAT_BACKUP_TO_DIR=/srv/pb-backups\n' | sudo install -m 0600 /dev/stdin /root/place.env

step "everything on this machine, a zone with only the owner's records, and backups"
echo "$(docker inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' pb-test-ca) $acme" | sudo tee -a /etc/hosts >/dev/null
open() { sudo curl -fsS --max-time 10 --cacert /etc/ssl/certs/ca-certificates.crt "https://$1.$domain/${2:-}" "${@:3}"; } # as a visitor: by its name alone
all_open() { # every name leads here and has a certificate that everybody trusts
  local name code
  for name in api app admin s3 errors; do until_record "$name" "$here" "the name does not lead here"; done
  [ "$(open app)" = page-console:1 ] && [ "$(open admin)" = page-admin:1 ] || fail "app. shows '$(open app)' and admin. shows '$(open admin)'"
  open api healthz >/dev/null && open s3 healthz >/dev/null || fail "api. or s3. does not open under its name"
  for _ in $(seq 60); do # nobody has this tunnel: only the edge's certificate counts
    code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 --cacert /etc/ssl/certs/ca-certificates.crt "https://nobody.tunnel.$domain/" 2>"$work/tunnel") && return 0
    sleep 3
  done
  fail "a name below tunnel. has no valid certificate: $code $(cat "$work/tunnel")"
}
sudo nft -f - <<<'table inet pb_test { chain input { type filter hook input priority -300; tcp dport 80 drop; }; }' # certificates need no port
change() { { echo "server $here"; cat; echo send; } | docker exec -i pb-test-dns nsupdate -y "hmac-sha256:paperboat:$dns_key"; }
zone() { docker exec pb-test-dns dig -y "hmac-sha256:paperboat:$dns_key" "@$here" "$domain" axfr | awk '{ print $1 }' | grep "\.$domain\.$" | grep -vE "^(ns|www)\." | sort -u || true; } # without the owner's records
clear_zone() { [ -z "$(zone)" ] || zone | sed 's/^/update delete /' | change; } # what the installation before made
clear_zone
[ -z "$(zone)" ] || fail "the zone still holds $(zone)"
docker rm -f pb-test-postgres >/dev/null 2>&1 || true
install_line
sudo install -d -m 0755 /etc/paperboat
sudo install -m 0600 /dev/stdin "$settings" <<SETTINGS
PAPERBOAT_PARTS=server,console,admin,storage,database,node,tracker
PAPERBOAT_REGION_NAME=Frankfurt
PAPERBOAT_REGION_ID=frankfurt
PAPERBOAT_NODE_ID=frankfurt-1
PAPERBOAT_SERVER_IMAGE=$image
PAPERBOAT_REGISTRY_USER=reader
PAPERBOAT_REGISTRY_TOKEN_FILE=/root/registry-token
PAPERBOAT_DOMAIN=$domain
PAPERBOAT_ADDRESS=$(hostname -I | cut -d' ' -f1)
PAPERBOAT_OPERATOR_EMAIL=ops@example.test
PAPERBOAT_DNS_PROVIDER=rfc2136
PAPERBOAT_DNS_SERVER=$here:53
PAPERBOAT_DNS_KEY_NAME=paperboat
PAPERBOAT_DNS_KEY_ALG=hmac-sha256
PAPERBOAT_DNS_KEY=$dns_key
$(sudo cat /root/place.env)
SETTINGS
echo registry-token | sudo install -m 0600 /dev/stdin /root/registry-token
echo "update add app.$domain 5 A 203.0.113.9" | change
if pbh apply >"$work/refused" 2>&1; then fail "a name that leads elsewhere was accepted"; fi
grep -q "app.$domain already points to 203.0.113.9" "$work/refused" || { cat "$work/refused"; fail "the refusal does not say what leads where"; }
[ "$(record "app.$domain")" = 203.0.113.9 ] && ! sudo test -e "$state/server.json" || fail "a refused name changed something"
echo "update delete app.$domain" | change
pbh apply >"$work/applied" 2>&1 || { sed 's/pbrk-[a-z0-9-]*/(key)/' "$work/applied"; fail "pbh apply"; }
all_open
grep -o 'pbrk-[a-z0-9-]*' "$work/applied" | sudo install -m 0600 /dev/stdin /root/recovery-key
sudo test -s /root/recovery-key || fail "no recovery key was shown"

website() {
step "the owner's website gets its certificate through the edge, on port 443: port 80 is closed"
certificates() { sed "s/challenges dns-01.*/challenges dns-01$1/" "$work/ca.conf" >"$work/ca2.conf" && cat "$work/ca2.conf" >"$work/ca.conf" && docker exec pb-test-ca caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1; }
certificates " tls-alpn-01" || fail "the certificate authority takes no tls-alpn-01"
echo "update add shop.$domain 5 A $here" | change
site "shop.$domain" shop
pbh apply >"$work/applied" 2>&1
for _ in $(seq 90); do [ "$(open shop 2>/dev/null)" = shop ] && break; sleep 2; done
[ "$(open shop)" = shop ] || fail "the owner's website gets no certificate through the edge"
certificates "" || fail "the certificate authority does not go back to dns-01"
sudo rm "$sites/shop.caddy"
echo "update delete shop.$domain" | change
pbh apply >>"$work/applied" 2>&1
! grep -q pbrk- "$work/applied" || fail "the recovery key is shown again"
}

tracker() { # PATH: what its owner's token reads
  sudo python3 -I - "$state/tracker/keys.json" "http://127.0.0.1:3910/api/0/organizations/paperboat/$1" <<'READ'
import json, sys, urllib.request
token = json.load(open(sys.argv[1]))["token"]
print(urllib.request.urlopen(urllib.request.Request(sys.argv[2], headers={"Authorization": "Bearer " + token}), timeout=10).read().decode())
READ
}
until_reported() { # PROJECT...: each of them holds an error
  local missing
  for _ in $(seq 60); do
    missing=$(tracker 'issues/?limit=100' | python3 -c 'import json, sys; print(*sorted(set(sys.argv[1:]) - {i["project"]["slug"] for i in json.load(sys.stdin)}))' "$@")
    [ -n "$missing" ] || return 0
    sleep 2
  done
  pbh logs tracker | tail -n 150 | cut -c1-300
  fail "the tracker holds no error of: $missing"
}
given() { # the address every part was given, one a line
  { sudo grep -rhoE "https://[0-9a-f]{32}@errors\.$domain/[1-7]" "$state/server"; for page in console admin; do docker exec "$(docker ps -qf name=$page-)" env | sed -n 's/^PAPERBOAT_SENTRY_DSN=//p'; done; } | sort -u
}
answering() {
step "the error tracker answers"
for _ in $(seq 150); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done # its first start makes its tables
tracker issues/ >/dev/null || { pbh logs tracker | tail -n 30; fail "the error tracker does not answer"; }
[ "$(sudo curl -sS -o /dev/null -w '%{http_code}' --max-time 10 --cacert /etc/ssl/certs/ca-certificates.crt -d '{}' "https://errors.$domain/_allauth/browser/v1/auth/signup")" = 403 ] || fail "strangers can sign up to the tracker"
}
sends() { # an error to each address, as the parts send: by the tracker's public name and certificate
step "every part's address takes an error, with nothing typed"
[ "$(given | sed 's,.*/,,' | sort -u | tr -d '\n')" = 1234567 ] || fail "not every part was given an address: $(given | sed 's,.*/,,' | tr '\n' ' ')"
while read -r dsn; do
  key=${dsn#https://}
  open errors "api/${dsn##*/}/store/" -H "X-Sentry-Auth: Sentry sentry_version=7, sentry_key=${key%%@*}" -d "{\"event_id\":\"$(openssl rand -hex 16)\",\"level\":\"error\",\"platform\":\"other\",\"message\":\"from the install test\"}" >/dev/null || fail "project ${dsn##*/} takes no error"
done <<<"$(given)"
until_reported server console admin edge relay pb app
}
nodes_report() {
step "relay and edge send through the server what waited"
# A relay and an edge that could not send a report yet send it after their next start, through the server.
for _ in $(seq 90); do [ "$(running | wc -w)" = 2 ] && break; sleep 2; done # the edge before the last change ends its connections
nodes=$(running)
[ "$(wc -w <<<"$nodes")" = 2 ] || fail "relay and edge do not both run, once each"
for program in relay edge; do
  printf '[{"report":{"support_reference":"support_01234567-89ab-4def-8123-456789abcdef","component":"paperboat-%s","release":"%s","operation":"service_lifecycle","stage":"serve","code":"service_failed","cause":"internal","error_type":"error"},"at":"%s"}]' \
    "$program" "$v1" "$(date -u +%FT%TZ)" | sudo install -m 0600 /dev/stdin "$state/state/$program-waiting-reports.json"
done
docker kill $nodes >/dev/null # stopped, they would write the files anew
until_reported relay edge
}
log_lines() {
step "the server's log lines reach the tracker"
for _ in $(seq 60); do lines=$(tracker 'logs/?limit=200' | python3 -c 'import collections, json, sys; print(dict(collections.Counter(l["projectId"] for l in json.load(sys.stdin))))'); [[ $lines != *"1:"* ]] || break; sleep 2; done
echo "measured: log lines by project $lines"
[[ $lines == *"1:"* ]] || fail "the tracker holds no log line of the server"

}
# What must hold whatever the tracker does: Paperboat answers as fast as ever and does not grow.
asks() { # WHEN: 1,200 requests over four connections, while the tracker is as it is
  sudo python3 -I - "api.$domain" <<'ASK' >"$work/asked" || { cat "$work/asked"; fail "$1 Paperboat does not answer"; }
import concurrent.futures, http.client, ssl, sys, time
context = ssl.create_default_context(cafile="/etc/ssl/certs/ca-certificates.crt")
def ask(_):
    server, took = http.client.HTTPSConnection(sys.argv[1], timeout=20, context=context), []
    for _ in range(300):
        began = time.monotonic()
        try: server.request("GET", "/v1/me"); answer = server.getresponse(); answer.read()
        except http.client.RemoteDisconnected: server.close(); server.request("GET", "/v1/me"); answer = server.getresponse(); answer.read() # it ended an old connection
        if answer.status >= 500: raise OSError(f"HTTP {answer.status}")
        took.append(time.monotonic() - began)
    return took
with concurrent.futures.ThreadPoolExecutor(4) as pool: took = sorted(t for part in pool.map(ask, range(4)) for t in part)
print(round(took[len(took) * 95 // 100] * 1000), round(took[-1] * 1000))
ASK
  local most; read -r most slowest <"$work/asked"
  echo "measured: $1 95 of 100 requests took at most $most ms, the slowest $slowest ms"
  [ "$most" -lt 1000 ] || fail "$1 Paperboat is slow"
}
sizes() { # container and MiB of every part of Paperboat
  local id
  for id in $(docker ps -qf name=server-) $(docker ps -qf name=console-) $(docker ps -qf name=admin-) $(running); do
    docker stats --no-stream --format '{{.Name}} {{.MemUsage}}' "$id" | awk '{ n = $2; unit = n; sub(/[A-Za-z]+/, "", n); sub(/[0-9.]+/, "", unit); print $1, int(n * (unit == "GiB" ? 1024 : unit == "KiB" ? 1 / 1024 : 1)) }'
  done
}
grew() { # WHEN: compared with the sizes in $work/sizes
  local name size was
  while read -r name size; do
    was=$(awk -v name="$name" '$1 == name { print $2 }' "$work/sizes")
    echo "measured: $1 $name uses $size MiB, before ${was:-unknown}"
    [ -z "$was" ] || [ $((size - was)) -lt 100 ] || fail "$1 $name grew from $was to $size MiB"
  done < <(sizes)
}

flood() {
step "many errors at once"
container=$(docker ps -qf name=-tracker)
docker inspect "$container" | grep -qF -e postgres:// -e SECRET_KEY= && fail "docker inspect shows a secret of the tracker"
key=$(given | sed -n 's,^https://\(.*\)@.*/7$,\1,p')
[ -n "$key" ] || fail "the app has no address to send to"
asks "before them"
sizes >"$work/sizes"
python3 - "$key" <<'FLOOD' &
import concurrent.futures, json, sys, time, urllib.request, uuid
def send(i, old=False):
    event = json.dumps({"event_id": uuid.uuid4().hex, "level": "error", "platform": "other", "message": f"kind {i % 50}", "extra": {"text": "x" * 2000}})
    body = event if old else json.dumps({}) + "\n" + json.dumps({"type": "event"}) + "\n" + event + "\n"
    request = urllib.request.Request("http://127.0.0.1:3910/api/7/" + ("store/" if old else "envelope/"), body.encode(), {"X-Sentry-Auth": "Sentry sentry_version=7, sentry_key=" + sys.argv[1]})
    if time.monotonic() - start > 120: return "not sent"
    try: return urllib.request.urlopen(request, timeout=10).status
    except urllib.error.HTTPError as error: return error.code
    except OSError as error: return type(error).__name__
bad = 0
# As our programs send, and by the old address, where each event needs two database connections, as most of the tracker's pages do.
for name, count, old in ("errors", 4000, False), ("errors by the old address", 400, True):
    start = time.monotonic()
    with concurrent.futures.ThreadPoolExecutor(16) as pool: codes = list(pool.map(lambda i: send(i, old), range(count)))
    answers = {c: codes.count(c) for c in set(codes)}
    print("measured:", count, name, "in", round(time.monotonic() - start), "s, answers", answers, flush=True)
    bad += sum(n for c, n in answers.items() if c not in (200, 429))
sys.exit(1 if bad else 0)
FLOOD
sending=$!
sleep 2
asks "while they come"
echo "the tracker's connections meanwhile:"
sudo runuser -u postgres -- psql -X -At -p "$(pg_lsclusters -h | awk '$2 == "paperboat" { print $3 }')" -c "select state, wait_event_type, wait_event, now() - xact_start, left(regexp_replace(query, '\\s+', ' ', 'g'), 160) from pg_stat_activity where usename = 'glitchtip'" || true
sent=0; wait "$sending" || sent=$?
answers || fail "many errors stopped the server"
grew "after them"
docker stats --no-stream --format 'measured: after them the tracker uses {{.MemUsage}} and {{.CPUPerc}}' "$container"
began=$SECONDS
for _ in $(seq 60); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done
if tracker issues/ >/dev/null 2>&1; then echo "measured: the tracker answered again after $((SECONDS - began)) s"
else echo "measured: the tracker did not answer within $((SECONDS - began)) s"; docker logs --tail 60 "$container" 2>&1 | cut -c1-300; fi
echo "measured: its database $(sudo runuser -u postgres -- psql -X -Atq -p "$(pg_lsclusters -h | awk '$2 == "paperboat" { print $3 }')" -d glitchtip -c 'select pg_size_pretty(pg_database_size(current_database()))'), its files $(sudo du -sh "$state/tracker" | cut -f1), its image $(docker image inspect -f '{{.Size}}' "$(docker inspect -f '{{.Image}}' "$container")" | numfmt --to=iec)"
[ "$sent" = 0 ] || fail "not every error got an answer from the tracker"
}

restarts() { # sets took: the seconds until the server and the console answer
  local began=$SECONDS
  sudo systemctl restart paperboat-selfhost
  for _ in $(seq 120); do answers 2>/dev/null && [ "$(open app 2>/dev/null)" = page-console:1 ] && break; sleep 1; done
  answers && [ "$(open app)" = page-console:1 ] || fail "Paperboat does not come back after a restart"
  took=$((SECONDS - began))
}
silent_tracker() {
step "a tracker that takes connections and never answers"
restarts # what a restart takes anyway: the edge first ends its connections
usual_time=$took
for _ in $(seq 60); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done
container=$(docker ps -qf name=-tracker)
sizes >"$work/sizes"
docker pause "$container" >/dev/null
for round in 1 2 3; do asks "with a silent tracker, round $round,"; sleep 20; done
grew "with a silent tracker"
restarts
echo "measured: a restart took $usual_time s, with a silent tracker $took s"
sudo journalctl --no-pager -t paperboat-edge | grep _drain_deadline | tail -n 6 | cut -c1-300 || true # what a stop cut
[ "$usual_time" -lt 30 ] && [ "$took" -lt 30 ] || fail "a restart takes longer than 30 s"
[ "$took" -lt $((usual_time + 20)) ] || fail "a silent tracker holds the restart up"
}

own_tracker() {
step "the owner's own tracker, and back"
sudo cp "$settings" /root/with-tracker.env
sudo sed -i 's/^\(PAPERBOAT_PARTS=.*\),tracker/\1/' "$settings"
echo "PAPERBOAT_SENTRY_DSN=https://own@tracker.example.test/3" | sudo tee -a "$settings" >/dev/null
pbh apply >"$work/applied" 2>&1 || { cat "$work/applied"; fail "an own tracker"; }
for page in console admin; do docker exec "$(docker ps -qf name=$page-)" env | grep -qx PAPERBOAT_SENTRY_DSN=https://own@tracker.example.test/3 || fail "the $page does not report to the owner's tracker"; done
[ -z "$(docker ps -qf name=-tracker)" ] || fail "the tracker of this machine still runs"
sudo install -m 0600 /root/with-tracker.env "$settings"
echo "PAPERBOAT_ERROR_TRACKER_HOST=bugs.$other" | sudo tee -a "$settings" >/dev/null # under another domain for a while
pbh apply >"$work/applied" 2>&1 || { cat "$work/applied"; fail "the tracker under another domain"; }
for _ in $(seq 60); do [ "$(record "bugs.$other")" = "$here" ] && break; sleep 1; done
sudo curl -fsS --max-time 10 --cacert /etc/ssl/certs/ca-certificates.crt "https://bugs.$other/healthz" >/dev/null || fail "the tracker does not open under another domain, which leads to '$(record "bugs.$other")'"
sudo install -m 0600 /root/with-tracker.env "$settings"
sudo rm /root/with-tracker.env
pbh apply >"$work/applied" 2>&1 || { cat "$work/applied"; fail "back to the tracker of this machine"; }
for _ in $(seq 60); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done
until_reported server console admin edge relay pb app # what it had is still there

}
back_in_time() {
step "back in time"
person test-early
# At that moment there was no error tracker yet; it is added after it.
sql 'drop database glitchtip with (force)'; sql 'drop role glitchtip'
sleep 2; moment=$(date '+%F %T'); sleep 2
person test-late
pbh apply >"$work/applied" 2>&1 || { cat "$work/applied"; fail "adding the tracker's database"; }
sudo pbh restore --to "$moment" --yes
answers || fail "the server does not answer after going back"
[ "$(people)" = test-early ] || fail "after going back there are: $(people)"
for _ in $(seq 150); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done # it makes its tables again
sends

}
new_machine() {
step "a new machine"
person test-after
sql 'select pg_switch_wal()' >/dev/null
sudo runuser -u postgres -- pgbackrest --stanza=paperboat --log-level-console=error check
made=$(sudo sha256sum "$state/server/data/session_keys")
pbh uninstall --remove-data --yes
sudo rm -f /root/registry-token
install_line
echo "PAPERBOAT_ADDRESS=$(hostname -I | cut -d' ' -f1)" | sudo tee -a /root/place.env >/dev/null # the new machine's
sudo pbh restore --from /root/place.env --recovery-key-file /root/recovery-key
all_open
[ "$(people)" = test-after,test-early ] || fail "after the restore there are: $(people)"
for _ in $(seq 150); do tracker issues/ >/dev/null 2>&1 && break; sleep 2; done
until_reported server console admin edge relay pb app # they were in the backup, and its keys came with it
[ "$(sudo sha256sum "$state/server/data/session_keys")" = "$made" ] || fail "the server's keys are not the old ones"
began=$SECONDS serving=$(docker ps -qf name=server-)
pbh apply >"$work/applied" # the settings and the file they name came back
echo "the apply after the restore took $((SECONDS - began)) s"
[ $((SECONDS - began)) -lt 120 ] || { cat "$work/applied"; fail "an apply after a restore makes people wait"; }
[ "$(docker ps -qf name=server-)" = "$serving" ] || { cat "$work/applied"; fail "an apply without a change replaced the restored server"; }
tail -n 6 "$work/applied" | tr '\n' ' ' | grep -q "^Ports to open .* TCP .*7274, .* UDP .*7273-7275 .* Both *10000-59999 .* ICMP " || { cat "$work/applied"; fail "the last lines do not name the ports to open"; }
pbh uninstall --remove-data --yes
sudo test ! -e "$state" || fail "$state is still there"
[ ! -e /etc/paperboat ] && ! pg_lsclusters -h | grep -q paperboat || fail "the settings or the database are still there"
}
own_cloud() {
step "our own cloud: the edition with WorkOS and Stripe, every part under another domain than PAPERBOAT_DOMAIN"
clear_zone
# It also publishes the releases, under the get. name its pbh and server were built with: the one name whose certificate comes over port 80.
sudo nft delete table inet pb_test
sed 's/challenges dns-01/& http-01/' "$work/ca.conf" >"$work/ca2.conf" && cat "$work/ca2.conf" >"$work/ca.conf" # the mounted file stays the same one
docker exec pb-test-ca caddy reload --config /etc/caddy/Caddyfile >/dev/null 2>&1 || fail "the certificate authority takes no http-01"
install_line
pbh_of "$v1" "$work/own" "get.$other"
for installed in /usr/local/lib/paperboat-selfhost/pbh /usr/local/bin/pbh; do sudo install -m 0755 "$work/own" "$installed"; done # the service's and the command
sudo install -d -m 0755 /etc/paperboat
openssl genrsa 2048 2>/dev/null | sudo install -m 0600 /dev/stdin /etc/paperboat/github-app.pem
sudo install -m 0600 /dev/stdin "$settings" <<SETTINGS
PAPERBOAT_PARTS=server,console,admin,storage,database
PAPERBOAT_SERVER_IMAGE=$registry/server-ee
PAPERBOAT_REGISTRY_USER=reader
PAPERBOAT_REGISTRY_TOKEN=registry-token
PAPERBOAT_DOMAIN=$domain
PAPERBOAT_PUBLIC_BASE_URL=https://rpc.$other
PAPERBOAT_STORAGE_HOST=files.$other
PAPERBOAT_BROWSER_LOGIN_ORIGIN=https://start.$other
PAPERBOAT_ADMIN_ORIGIN=https://panel.$other
PAPERBOAT_TUNNEL_BASE_DOMAIN=tunnel.$other
PAPERBOAT_MAIL_SITE_URL=https://$other
PAPERBOAT_ADDRESS=$here
PAPERBOAT_OPERATOR_EMAIL=ops@example.test
PAPERBOAT_DNS_PROVIDER=rfc2136
PAPERBOAT_DNS_SERVER=$here:53
PAPERBOAT_DNS_KEY_NAME=paperboat
PAPERBOAT_DNS_KEY_ALG=hmac-sha256
PAPERBOAT_DNS_KEY=$dns_key
PAPERBOAT_WORKOS_CLIENT_ID=client_test
PAPERBOAT_WORKOS_API_KEY=sk_test_0123456789
PAPERBOAT_WORKOS_ACTIONS_SECRET=actions-secret-0123456789
PAPERBOAT_MCP_AUTHORIZATION_SERVER=https://login.example.test
PAPERBOAT_STRIPE_API_KEY=sk_test_0123456789
PAPERBOAT_STRIPE_WEBHOOK_SECRET=whsec_0123456789
PAPERBOAT_GITHUB_APP_ID=1
PAPERBOAT_GITHUB_APP_SLUG=test-app
PAPERBOAT_GITHUB_APP_PRIVATE_KEY_FILE=/etc/paperboat/github-app.pem
PAPERBOAT_GITHUB_CLIENT_ID=github-client
PAPERBOAT_GITHUB_CLIENT_SECRET=github-secret-0123456789
PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/2
PAPERBOAT_STATUS_ADMIN_URL=https://status.example.test
PAPERBOAT_STATUS_ADMIN_TOKEN=status-token-0123456789
SETTINGS
pbh apply >"$work/applied" 2>&1 || { sed 's/pbrk-[a-z0-9-]*/(key)/' "$work/applied"; fail "pbh apply"; }
visit() { sudo curl -fsS --max-time 10 --cacert /etc/ssl/certs/ca-certificates.crt "https://$1"; }
for name in rpc start panel files; do
  for _ in $(seq 60); do [ "$(record "$name.$other")" = "$here" ] && break; sleep 1; done
  [ "$(record "$name.$other")" = "$here" ] || fail "$name.$other leads to '$(record "$name.$other")'"
done
for name in api app admin s3; do [ -z "$(record "$name.$domain")$(record "$name.$other")" ] || fail "a part has a second name, $name."; done
[ "$(visit "start.$other/")" = page-console:1 ] && [ "$(visit "panel.$other/")" = page-admin:1 ] || fail "the pages do not open"
visit "rpc.$other/healthz" >/dev/null || fail "the API does not answer"
visit "files.$other/healthz" >/dev/null || fail "the file storage does not answer"
sudo grep -qx "PAPERBOAT_DIAGNOSTICS_OBJECT_ENDPOINT=https://files.$other" "$state/server/env" || fail "the server does not use the file storage by its name"
releases=/opt/paperboat/releases # as the release workflow finds an empty machine and publishes the first release
[ -d "$releases/staging" ] && [ -d "$releases/current" ] && [ ! -e "$releases/current/tuf" ] || fail "the machine is not ready for the first release"
sudo install -d -m 0755 "$releases/current/tuf/targets"
echo '{}' | sudo tee "$releases/current/tuf/targets/probe.json" >/dev/null
[ "$(record "get.$other")" = "$here" ] || fail "get.$other leads to '$(record "get.$other")'"
for _ in $(seq 60); do [ "$(visit "get.$other/tuf/targets/probe.json" 2>/dev/null)" = '{}' ] && break; sleep 1; done # its certificate is on the way
[ "$(visit "get.$other/tuf/targets/probe.json")" = '{}' ] || fail "the releases are not served"
echo "update add shop.$domain 5 A $here" | change
site "shop.$domain" shop
pbh apply >/dev/null
for _ in $(seq 60); do [ "$(visit "shop.$domain/" 2>/dev/null)" = shop ] && break; sleep 2; done
[ "$(visit "shop.$domain/")" = shop ] || fail "the owner's website gets no certificate"
sudo docker exec "$(docker ps -qf name=console-)" env >"$work/console" && sudo docker exec "$(docker ps -qf name=admin-)" env >"$work/admin"
for line in WORKOS_CLIENT_ID=client_test "WORKOS_REDIRECT_URI=https://start.$other/auth/callback" PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/2; do
  grep -qxF "$line" "$work/console" || fail "the console does not get ${line%%=*}"
done
grep -q STATUS_ADMIN_TOKEN "$work/console" && fail "the console holds the admin panel's token"
grep -qx STATUS_ADMIN_TOKEN=status-token-0123456789 "$work/admin" || fail "the admin panel does not get the status page's token"
pbh admin link >"$work/link" && grep -q "/login#email=.*&invite=" "$work/link" && [ "$(wc -l <"$work/link")" = 2 ] || fail "there is no way into the admin panel"
console=$(docker ps -qf name=console-)
sudo sed -i 's|^PAPERBOAT_SENTRY_DSN=.*|PAPERBOAT_SENTRY_DSN=https://pages@errors.example.test/3|' "$settings"
pbh apply >/dev/null
[ "$(docker ps -qf name=console-)" != "$console" ] || fail "a changed setting does not reach the console"
pbh uninstall --remove-data --yes
}

part answering
if has reports; then part website; part nodes_report; part log_lines; fi
part sends
if has flood; then
  part flood
  part silent_tracker
  docker unpause "$(docker ps -aqf name=-tracker)" >/dev/null 2>&1 || true
fi
if has moves; then
  part own_tracker
  if sudo test -e /root/with-tracker.env; then # it stopped in between
    sudo install -m 0600 /root/with-tracker.env "$settings"
    pbh apply >/dev/null 2>&1 || true
  fi
  part back_in_time
  part new_machine
fi
if has reports; then
  sudo pbh uninstall --remove-data --yes >/dev/null 2>&1 || true
  part own_cloud
fi
[ -z "$failed" ] || { echo "FAIL: parts that failed:$failed" >&2; exit 1; }
echo "one machine: PASS"
