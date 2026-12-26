#!/bin/sh
# Fresh-host qualification of the one-liner installer (S4-02/S4-04) in a throwaway systemd
# container: install, health, idempotent re-run, uninstall, reinstall, data removal.
#   qualify-fresh-host.sh --base ubuntu:24.04 [--platform linux/amd64]
#   qualify-fresh-host.sh --base ubuntu:20.04 --expect-refusal
#   qualify-fresh-host.sh --base ubuntu:24.04 --published https://<get host>/selfhost
#     (the real published one-liner and its auto-detected address instead of the local origin)
#   qualify-fresh-host.sh --ssh HOST --published URL
#     (the same run on a real machine reached over ssh with passwordless sudo, e.g. amd64 hardware;
#      Docker stays installed afterwards, everything pbh created is removed)
# PAPERBOAT_QUALIFY_LINES holds two unused install lines of one region (console, Add node, or admin panel, Add node), one per line:
# the node is added with the first and set up again with the second. The host's TCP 7277 must be reachable from their server. Remove the
# node there afterwards. A refusal needs no lines.
# Needs docker (set DOCKER="sudo docker" if required), PAPERBOAT_SELFHOST_RELAY_IMAGE and
# PAPERBOAT_SELFHOST_EDGE_IMAGE (published images, each with its @sha256 digest). Everything it creates is removed on exit.
set -eu
base=ubuntu:24.04 platform='' refusal=false published='' ssh=''
while [ "$#" -gt 0 ]; do
 case "$1" in
  --base) base=$2; shift 2;; --platform) platform=$2; shift 2;;
  --published) published=$2; shift 2;; --ssh) ssh=$2; shift 2;; --expect-refusal) refusal=true; shift;; *) echo "unknown argument: $1" >&2; exit 2;;
 esac
done
lines=${PAPERBOAT_QUALIFY_LINES:-}
[ "$refusal" = true ] || [ "$(printf '%s\n' "$lines" | grep -c 'PAPERBOAT_JOIN=.* --api https://')" = 2 ] || { echo 'set PAPERBOAT_QUALIFY_LINES to two install commands' >&2; exit 2; }
api=$(printf '%s\n' "$lines" | sed -n '1s/.* --api \([^ ]*\).*/\1/p')
token() { printf '%s\n' "$lines" | sed -n "$1s/.*PAPERBOAT_JOIN=\([^ ]*\).*/\1/p"; }
docker=${DOCKER:-docker}
[ -n "$published" ] || : "${PAPERBOAT_SELFHOST_RELAY_IMAGE:?set the published relay image}" "${PAPERBOAT_SELFHOST_EDGE_IMAGE:?set the published edge image}"
repo=$(CDPATH= cd -- "$(dirname -- "$0")/../.." && pwd)
work=$(mktemp -d "$repo/.build/qualify.XXXXXX" 2>/dev/null || { mkdir -p "$repo/.build" && mktemp -d "$repo/.build/qualify.XXXXXX"; })
id=$(basename "$work" | tr 'A-Z.' 'a-z-')
name=pbh-qualify-$id
step() { printf '== %s\n' "$*"; }
fail() { printf 'FAIL: %s\n' "$*" >&2; exit 1; }
cleanup() { fresh_host_down; rm -rf "$work"; }
trap cleanup EXIT HUP INT TERM
. "$repo/tools/fresh-host.sh"

if [ -n "$ssh" ]; then
 [ -n "$published" ] || { echo '--ssh needs --published' >&2; exit 2; }
 inside() { printf '%s\n' "$1" | ssh -o BatchMode=yes -o ConnectTimeout=20 "$ssh" sudo sh; }
 fresh_host_up() { :; }
 fresh_host_down() { :; }
 base=$ssh
 arch=$(ssh -o BatchMode=yes "$ssh" uname -m)
else
 arch=$($docker run --rm ${platform:+--platform "$platform"} "$base" uname -m)
fi
case "$arch" in x86_64) arch=amd64;; aarch64) arch=arm64;; *) fail "unexpected architecture $arch";; esac
if [ -z "$published" ]; then
step "build the $arch package and installer"
export PAPERBOAT_SELFHOST_DOCS_URL=https://docs.example.test/
export PAPERBOAT_SELFHOST_ADDRESS_URL=https://address.example.test/selfhost/address
# Server mode is not qualified here; its images only need to be valid references for the build.
unused=example.test/unused@sha256:$(printf '%064d' 0)
export PAPERBOAT_SELFHOST_IMAGES="relay $PAPERBOAT_SELFHOST_RELAY_IMAGE
edge $PAPERBOAT_SELFHOST_EDGE_IMAGE
server $unused
server-ee $unused
console $unused
admin $unused
caddy $unused"
export PAPERBOAT_SELFHOST_RELEASE_URL=${PAPERBOAT_SELFHOST_RELEASE_URL:-https://releases.example.test/tuf}
version=2026.01.01.1
"$repo/helper/deploy/package-selfhost.sh" "$version" "$arch" "$work/site" >/dev/null
# A throwaway signing key stands in for the release key: the installer under test is a copy that embeds its public half.
ssh-keygen -q -t ed25519 -N '' -C qualify -f "$work/signkey"
pub=$(cut -d' ' -f1,2 "$work/signkey.pub")
sed "s|^allowed_signers=.*|allowed_signers='paperboat-release namespaces=\"paperboat-release\" $pub'|" "$repo/helper/deploy/install.sh" > "$work/site/install"
sh "$repo/cli/tools/sign-release-assets.sh" "$work/site" "selfhost-$version" "$work/signkey" "$work/site/install"
# GitHub's tag listing the installer reads to find the newest self-host release (served under the last path component).
printf '[{"ref":"refs/tags/selfhost-%s"}]\n' "$version" > "$work/site/selfhost-"

step "create the throwaway HTTPS origin standing in for GitHub, and the fresh $base host"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$work/ca.key" -out "$work/ca.crt" -days 2 -subj "/CN=pbh-qualify-ca" 2>/dev/null
openssl req -newkey rsa:2048 -nodes -keyout "$work/srv.key" -out "$work/srv.csr" -subj "/CN=github.com" 2>/dev/null
printf 'subjectAltName=DNS:github.com,DNS:api.github.com\n' > "$work/ext"
openssl x509 -req -in "$work/srv.csr" -CA "$work/ca.crt" -CAkey "$work/ca.key" -CAcreateserial -out "$work/srv.crt" -days 2 -extfile "$work/ext" 2>/dev/null
cat > "$work/serve.py" <<'PY'
import http.server, ssl
class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory="/srv/site", **kwargs)
    def translate_path(self, path):
        return super().translate_path("/" + path.split("?")[0].rsplit("/", 1)[-1])
server = http.server.ThreadingHTTPServer(("127.0.0.1", 443), Handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain("/srv/rig/srv.crt", "/srv/rig/srv.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PY
 fresh_host_up -p 7277:7277 --add-host github.com:127.0.0.1 --add-host api.github.com:127.0.0.1
 inside 'mkdir -p /srv/site /srv/rig'
 $docker cp "$work/site/." "$name:/srv/site/"
 for f in srv.crt srv.key serve.py; do $docker cp "$work/$f" "$name:/srv/rig/$f"; done
 $docker cp "$work/ca.crt" "$name:/usr/local/share/ca-certificates/pbh-qualify-ca.crt"
 inside 'update-ca-certificates >/dev/null 2>&1; (nohup python3 -I /srv/rig/serve.py >/var/log/origin.log 2>&1 &); sleep 1'
 installer='curl -fsSL https://github.com/install | PB_REPO=example/paperboat sh -s --'
else
 step "fresh $base host"
 fresh_host_up -p 7277:7277
 installer="curl -fsSL '$published' | sh -s --"
fi

if [ "$refusal" = true ]; then
 step "unsupported system is refused before anything changes"
 if inside "$installer" > "$work/out" 2>&1; then fail "installer accepted $base"; fi
 grep -qi 'unsupported' "$work/out" || { cat "$work/out"; fail "refusal does not say the system is unsupported"; }
 inside '! command -v docker && ! test -e /usr/local/bin/pbh && ! test -e /etc/systemd/system/paperboat-selfhost.service' || fail "refused install changed the host"
 echo "PASS refusal on $base"; exit 0
fi

# with_line N: the installer as line N runs it. The token is in the environment, as in the line itself.
with_line() { printf '%s' "$installer --api $api" | sed "s/| /| PAPERBOAT_JOIN=$(token "$1") /"; }
step "fresh install with an install command"
inside "$(with_line 1)" > "$work/out" 2>&1 || { tail -30 "$work/out"; fail "install failed"; }
grep -qE '^This (server|node) is added\.' "$work/out" || fail "the machine was not added"
! grep -q "$(token 1)" "$work/out" || fail "the installer printed the token"
inside 'systemctl is-active --quiet paperboat-selfhost.service' || fail "service not active"
inside 'systemctl is-enabled --quiet paperboat-selfhost.service' || fail "service not enabled"
for capability in relay tunnel; do
 grep -q "^Preparing the $([ $capability = relay ] && echo relay || echo edge)$" "$work/out" || fail "$capability image was not prepared by the installer"
 inside "docker image inspect \"\$(sed -E 's/.*\"$capability\":\"([^\"]*)\".*/\\1/' /var/lib/paperboat-selfhost/images.json)\" >/dev/null" || fail "$capability image not present"
done
inside 'ss -ltn | grep -q ":7277 "' || fail "claim API not listening"
inside 'test "$(stat -c %a /var/lib/paperboat-selfhost)" = 700' || fail "state directory is not owner-only"
before=$(inside 'sha256sum /var/lib/paperboat-selfhost/tls.crt')

step "re-run is idempotent and keeps identity"
inside "$installer" > "$work/out2" 2>&1 || { tail -30 "$work/out2"; fail "re-run failed"; }
inside 'systemctl is-active --quiet paperboat-selfhost.service' || fail "service not active after re-run"
[ "$before" = "$(inside 'sha256sum /var/lib/paperboat-selfhost/tls.crt')" ] || fail "re-run changed the installation identity"

if [ -n "$published" ]; then
 step "upgrade in place keeps data; a failed upgrade leaves the previous version running"
 old_tag=${PAPERBOAT_QUALIFY_OLD_TAG:-2026.10.16.4}
 images() { inside 'cat /var/lib/paperboat-selfhost/images.json'; }
 current=$(images)
 old_args=''
 for capability in relay tunnel; do
  ref=$(printf '%s' "$current" | sed -E "s/.*\"$capability\":\"([^\"]*)\".*/\1/")
  flag=$capability; [ "$flag" != tunnel ] || flag=edge # the edge serves the tunnel capability; pbh names its image --edge-image
  ref=${ref%@*} # name:tag@sha256:<digest>
  # An image flag takes only a digest: the one the old release's tag has.
  digest=$(docker buildx imagetools inspect "${ref%:*}:$old_tag" --format '{{.Manifest.Digest}}') || fail "no digest for ${ref%:*}:$old_tag"
  old_args="$old_args --$flag-image ${ref%:*}:$old_tag@$digest"
 done
 inside "$installer $old_args" > "$work/out4" 2>&1 || { tail -30 "$work/out4"; fail "switching to the older images failed"; }
 [ "$(images)" != "$current" ] || fail "image versions did not change"
 inside 'systemctl is-active --quiet paperboat-selfhost.service' || fail "service not active on the older images"
 inside "$installer" > "$work/out5" 2>&1 || { tail -30 "$work/out5"; fail "upgrade to the current images failed"; }
 [ "$(images)" = "$current" ] || fail "upgrade did not restore the current images"
 [ "$before" = "$(inside 'sha256sum /var/lib/paperboat-selfhost/tls.crt')" ] || fail "upgrade changed the installation identity"
 bad_args=$(echo "$old_args" | sed -E "s/:$old_tag@sha256:[0-9a-f]+/:no-such-tag@sha256:$(printf '%064d' 0)/g")
 if inside "$installer $bad_args" > "$work/out6" 2>&1; then fail "an upgrade to a missing image succeeded"; fi
 [ "$(images)" = "$current" ] || fail "a failed upgrade changed the image configuration"
 inside 'systemctl is-active --quiet paperboat-selfhost.service' || fail "a failed upgrade stopped the service"
fi

step "uninstall keeps data, reinstall reuses it, confirmed removal deletes it"
inside 'pbh uninstall' >/dev/null 2>&1 || fail "uninstall failed"
inside '! test -e /etc/systemd/system/paperboat-selfhost.service && ! test -e /usr/local/bin/pbh && test -z "$(docker ps -aq --filter label=io.paperboat.pbh-owner)"' || fail "uninstall left service, command or containers"
inside 'test -f /var/lib/paperboat-selfhost/tls.crt' || fail "uninstall removed data without confirmation"
inside "$(with_line 2)" > "$work/out3" 2>&1 || fail "reinstall failed"
[ "$before" = "$(inside 'sha256sum /var/lib/paperboat-selfhost/tls.crt')" ] || fail "reinstall did not reuse the retained identity"
inside 'pbh uninstall --remove-data --yes' >/dev/null 2>&1 || fail "confirmed removal failed"
inside '! test -e /var/lib/paperboat-selfhost/tls.crt' || fail "confirmed removal kept data"
echo "PASS on $base ($arch)"
