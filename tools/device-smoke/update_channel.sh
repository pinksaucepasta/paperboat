#!/usr/bin/env bash
# A throwaway signed release channel on one host, for real `pb update` / rollback rounds (macOS and Linux).
#   tools/device-smoke/update_channel.sh setup  SRC WORK   builds FROM, GOOD and BAD, signs and serves GOOD
#   tools/device-smoke/update_channel.sh publish-bad WORK   signs BAD too (a newer version whose host child never gets ready)
#   tools/device-smoke/update_channel.sh stop WORK          stops the server and removes the certificate trust
# SRC is a checkout of the commit under test (the repository root), WORK an empty absolute directory. Run it ON the
# host that updates: it needs go (GO=, default go), openssl, python3 and passwordless sudo (trusts the one-off
# certificate in the system store; `stop` removes it). Same recipe as server/ee/e2e/e2e_update_p3_test.go: the
# e2etest build tag links a throwaway TUF root and this host:port as the asset host; every signature, digest, length
# and expiry check is the release build's. Env: PORT (8443), FAULT (degraded|exit|late, the BAD host child's fault).
# Output: WORK/bin/pb-from, pb-good, pb-bad and WORK/env (RELEASE_URL, versions). Install pb-from, then `pb update`
# must land pb-good; after publish-bad, `pb update` must roll back to pb-good (pending.json gone, last.json rolled_back,
# bad.json holds the BAD version).
set -euo pipefail

GO=${GO:-go}
PORT=${PORT:-8443}
FAULT=${FAULT:-degraded}
REPOSITORY=pinksaucepasta/paperboat
COMMIT=eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
INFO=github.com/pinksaucepasta/paperboat/cli/internal/buildinfo
fail() { echo "update_channel: $*" >&2; exit 1; }

os=$(uname -s)
case $os in Darwin) goos=darwin ;; Linux) goos=linux ;; *) fail "unsupported OS $os" ;; esac
case $(uname -m) in arm64 | aarch64) goarch=arm64 ;; x86_64) goarch=amd64 ;; *) fail "unsupported CPU" ;; esac

# trust adds or removes the one-off certificate in the system store (the root service verifies TLS with it).
trust() {
  if [ "$os" = Darwin ]; then
    if [ "$1" = add ]; then sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain "$2"
    else sudo security remove-trusted-cert -d "$2" || true; fi
  else
    if [ "$1" = add ]; then sudo cp "$2" /usr/local/share/ca-certificates/pb-update-channel.crt && sudo update-ca-certificates
    else sudo rm -f /usr/local/share/ca-certificates/pb-update-channel.crt && sudo update-ca-certificates --fresh; fi
  fi
}

build() { # build OUT PACKAGE TAGS LDFLAGS
  (cd "$SRC/cli" && CGO_ENABLED=0 GOOS=$goos GOARCH=$goarch "$GO" build -tags "$3" -trimpath -ldflags "$4" -o "$1" "$2")
}

link() { # link VERSION: the e2e channel's flags for a build of that version
  echo "$HOSTFLAG -X github.com/pinksaucepasta/paperboat/shared/tufroot.e2eRoot=$ROOT_B64 -X $INFO.Distribution=official -X $INFO.Version=$1 -X $INFO.Commit=$COMMIT -X $INFO.ProtocolVersion=1 -X $INFO.DefaultServerURL=$RELEASE_URL -X $INFO.DefaultReleaseURL=$RELEASE_URL"
}

# name_version VERSION: the channel is also the server, and pb goes only to the version its server names.
name_version() {
  mkdir -p "$WORK/serve/v1/client"
  printf '{"data":{"schema":"paperboat.client-update-policy/v1","revision":0,"minimum_version":"","reason":"","server_version":"%s"}}' "$1" >"$WORK/serve/v1/client/update-policy"
}

# publish VERSION BINARY REVISION: signs BINARY as the newest release (placeholders for the platforms this host is not).
publish() {
  local version=$1 binary=$2 revision=$3 art=$WORK/artifacts/$1 dl=$WORK/serve/$REPOSITORY/releases/download/$1
  mkdir -p "$art" "$dl"
  for target in linux-amd64 linux-arm64 darwin-arm64 windows-amd64 windows-arm64; do
    name=pb-$target; [ "${target%%-*}" = windows ] && name=$name.exe
    if [ "$target" = "$goos-$goarch" ]; then cp "$binary" "$art/$name"; cp "$binary" "$dl/$name"
    else printf 'e2e placeholder %s' "$target" >"$art/$name"; fi
  done
  for arch in amd64 arm64; do
    printf '{"schema":"paperboat.windows-native-qualification/v1","release_version":"%s","platform":"windows","architecture":"%s","status":"passed","native_tested":true,"windows_build":"26100","runner":"e2e"}' "$version" "$arch" >"$WORK/windows-$arch.json"
  done
  "$WORK/bin/release-plan" manifest -version "$version" -source-commit $COMMIT -toolchain "$("$GO" env GOVERSION)" -artifacts "$art" -output "$WORK/manifest-$version.json"
  "$WORK/bin/release-plan" plan -manifest "$WORK/manifest-$version.json" -policy-revision 1 -severity routine -cohort-seed "e2e-$version" -output "$WORK/plan-$version.json"
  python3 - "$WORK/plan-$version.json" <<'PY'
import json, sys
path = sys.argv[1]
doc = json.load(open(path))
for cohort in doc["cohorts"]:
    cohort["percentage"] = 100
doc["activation"]["stability_window_seconds"] = 60
open(path, "w").write(json.dumps(doc) + "\n")
PY
  "$WORK/bin/release-plan" validate -manifest "$WORK/manifest-$version.json" -plan "$WORK/plan-$version.json" -artifacts "$art"
  PAPERBOAT_TUF_CI=1 PAPERBOAT_TUF_ONLINE_KEY="$(cat "$WORK/keys/online.key")" PAPERBOAT_GITHUB_REPOSITORY=$REPOSITORY PAPERBOAT_RELEASE_SOURCE_COMMIT=$COMMIT \
    "$WORK/bin/paperboat-tuf" publish -repository "$WORK/serve/tuf" -version "$version" -artifacts "$art" -rollout-revision "$revision" \
    -manifest "$WORK/manifest-$version.json" -deployment-plan "$WORK/plan-$version.json" \
    -windows-amd64-native-evidence "$WORK/windows-amd64.json" -windows-arm64-native-evidence "$WORK/windows-arm64.json"
  PAPERBOAT_TUF_CI=1 "$WORK/bin/paperboat-tuf" verify-published -repository "$WORK/serve/tuf"
}

cmd=${1:-}
case $cmd in
setup)
  SRC=${2:?SRC}; WORK=${3:?WORK}
  [ -d "$SRC/cli" ] && [ "${WORK#/}" != "$WORK" ] || fail "usage: setup SRC WORK (absolute)"
  [ -z "$(ls -A "$WORK" 2>/dev/null)" ] || fail "$WORK is not empty"
  mkdir -p "$WORK/bin" "$WORK/keys" "$WORK/serve/tuf" "$WORK/artifacts"
  day=$(date -u +%Y.%m.%d); FROM=$day.1; GOOD=$day.2; BAD=$day.3
  RELEASE_URL=https://localhost:$PORT
  HOSTFLAG="-X github.com/pinksaucepasta/paperboat/shared/releaseindex.e2eDownloadHost=localhost:$PORT"
  cat >"$WORK/openssl.cnf" <<EOF
[req]
distinguished_name=dn
x509_extensions=ext
prompt=no
[dn]
CN=localhost
[ext]
subjectAltName=DNS:localhost,IP:127.0.0.1
basicConstraints=critical,CA:TRUE
keyUsage=critical,digitalSignature,keyCertSign
extendedKeyUsage=serverAuth
EOF
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -config "$WORK/openssl.cnf" -keyout "$WORK/tls.key" -out "$WORK/tls.pem" 2>/dev/null
  trust add "$WORK/tls.pem"
  build "$WORK/bin/paperboat-tuf" ./tools/tuf-repository e2etest "$HOSTFLAG"
  build "$WORK/bin/release-plan" ./tools/release-plan "" ""
  PAPERBOAT_TUF_CI=1 "$WORK/bin/paperboat-tuf" e2e-root -out "$WORK/keys"
  ROOT_B64=$(base64 <"$WORK/keys/root.json" | tr -d '\n')
  build "$WORK/bin/pb-from" ./cmd/pb e2etest "$(link "$FROM")"
  build "$WORK/bin/pb-good" ./cmd/pb e2etest "$(link "$GOOD")"
  build "$WORK/bin/pb-bad" ./cmd/pb e2etest,pbe2efault "$(link "$BAD") -X github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd.e2eHostdFaultMode=$FAULT"
  PAPERBOAT_TUF_CI=1 "$WORK/bin/paperboat-tuf" init -repository "$WORK/serve/tuf" -trusted-root "$WORK/keys/root.json"
  publish "$GOOD" "$WORK/bin/pb-good" 1
  name_version "$GOOD"
  cat >"$WORK/serve.py" <<'PY'
import functools, http.server, ssl, sys
work, port = sys.argv[1], int(sys.argv[2])
handler = functools.partial(http.server.SimpleHTTPRequestHandler, directory=work + "/serve")
server = http.server.ThreadingHTTPServer(("127.0.0.1", port), handler)
context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
context.load_cert_chain(work + "/tls.pem", work + "/tls.key")
server.socket = context.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PY
  nohup python3 "$WORK/serve.py" "$WORK" "$PORT" >"$WORK/serve.log" 2>&1 &
  echo $! >"$WORK/serve.pid"
  printf 'RELEASE_URL=%s\nFROM=%s\nGOOD=%s\nBAD=%s\nFAULT=%s\nPORT=%s\n' "$RELEASE_URL" "$FROM" "$GOOD" "$BAD" "$FAULT" "$PORT" >"$WORK/env"
  # The channel must answer before anything installs from it.
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    curl -fsS --cacert "$WORK/tls.pem" "$RELEASE_URL/tuf/metadata/timestamp.json" >/dev/null 2>&1 && break
    sleep 1
  done
  curl -fsS --cacert "$WORK/tls.pem" "$RELEASE_URL/tuf/metadata/timestamp.json" >/dev/null || fail "the channel does not answer at $RELEASE_URL"
  cat "$WORK/env"
  ;;
publish-bad)
  WORK=${2:?WORK}; SRC=; . "$WORK/env"
  publish "$BAD" "$WORK/bin/pb-bad" 2
  name_version "$BAD"
  echo "published $BAD"
  ;;
stop)
  WORK=${2:?WORK}
  [ ! -f "$WORK/serve.pid" ] || kill "$(cat "$WORK/serve.pid")" 2>/dev/null || true
  [ ! -f "$WORK/tls.pem" ] || trust remove "$WORK/tls.pem"
  ;;
*) fail "usage: setup SRC WORK | publish-bad WORK | stop WORK" ;;
esac
