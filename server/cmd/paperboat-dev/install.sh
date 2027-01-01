#!/bin/sh
# Installs the pb of the checkout that runs this Paperboat (make dev, make start) and adds this computer to it. It takes
# PB_TOKEN, PB_RECIPE and PB_NAME as the release's installer does (cli/tools/install.sh).
main() {
set -eu
server='{{server}}'
fail() { echo "pb installer: $*" >&2; exit 1; }
case $(uname -s) in Darwin) os=darwin ;; Linux) os=linux ;; *) fail "only macOS and Linux are supported" ;; esac
case $(uname -m) in x86_64|amd64) arch=amd64 ;; arm64|aarch64) arch=arm64 ;; *) fail "unsupported architecture: $(uname -m)" ;; esac
token=${PB_TOKEN:-}
unset PB_TOKEN || true
umask 077
temporary=$(mktemp -d)
temporary=$(cd "$temporary" && pwd -P)
trap 'rm -rf -- "$temporary"' EXIT HUP INT TERM
echo "Downloading pb for $os/$arch (the first time it is built, which can take some minutes)" >&2
curl -fsSL --max-time 900 "$server/pb-$os-$arch" -o "$temporary/pb" || fail "could not download pb from $server; see what make dev-logs says there"
chmod 0755 "$temporary" "$temporary/pb"
"$temporary/pb" install --json --server "$server" > "$temporary/installed" || { cat "$temporary/installed" >&2; fail "pb install failed"; }
pb=$(sed -n 's/.*"executable":"\([^"]*\)".*/\1/p' "$temporary/installed")
[ -x "$pb" ] || fail "pb install did not say where pb is"
echo "Installed pb to $pb" >&2
set -- --server "$server"
if [ -z "$token" ] && [ -z "${PB_RECIPE:-}" ]; then
  "$pb" login "$@"
  return
fi
[ -z "${PB_NAME:-}" ] || set -- "$@" --name "$PB_NAME"
if [ -z "${PB_RECIPE:-}" ]; then
  printf '%s' "$token" > "$temporary/token"
  set -- "$@" --enrollment-token-file "$temporary/token"
fi
"$pb" pair "$@"
}
main
