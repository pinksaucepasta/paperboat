#!/bin/sh
# Uploads a console build's source maps to GlitchTip under its release (GlitchTip takes sentry-cli's debug-id upload: the
# browser scripts in <dist>/static and the server and edge bundles in <dist>/server), then removes every source map from
# what the console host will receive (<dist>/static, <dist>/server and public). Run by tools/console-prod.sh on the unpacked build.
# Usage: tools/console-sourcemaps.sh <build dir> <dist dir name> <release>
# Environment: PB_SOURCEMAP_PROJECT (default console), PAPERBOAT_SENTRY_DSN (the app's DSN: its host is the GlitchTip to upload to; PB_GLITCHTIP_URL
# overrides it), PB_GLITCHTIP_TOKEN_FILE (default ~/.config/glitchtip/token), SENTRY_CLI (another sentry-cli, for tests).
# PB_SOURCEMAP_KEEP=<dir>: upload nothing, give the build its debug ids and put its scripts and maps into <dir>, to be uploaded later with
#   console-sourcemaps.sh <dir> . <release> (the image builds, console/Dockerfile and admin/Dockerfile). Here a failure is one.
# A skipped or failed upload warns and exits 0. Only a map that cannot be removed fails, so none is ever published.
set -eu
[ $# = 3 ] || { echo "usage: console-sourcemaps.sh <build dir> <dist dir name> <release>" >&2; exit 2; }
build=$1 dist=$2 release=$3
static=$build/$dist/static server=$build/$dist/server
[ -d "$static" ] || { echo "console-sourcemaps: $static is not a console build" >&2; exit 1; }
version=3.8.2
project=${PB_SOURCEMAP_PROJECT:-console} # the GlitchTip project of the app: console, or admin (tools/admin-prod.sh)

warn() {
  echo "console-sourcemaps: WARNING: $*; the deploy continues and stack traces of $release stay minified" >&2
}

# The image builds run in bun's image, which has no curl. What came is checked against the digest either way.
download() {
  if command -v curl >/dev/null; then
    curl -fsSL --retry 3 --max-time 180 -o "$2" "$1"
  else
    URL=$1 FILE=$2 bun -e 'await Bun.write(process.env.FILE, await fetch(process.env.URL, { signal: AbortSignal.timeout(180000) }))'
  fi
}

# The pinned release binary, checked against its published digest before every use: it is handed the upload token.
sentry_cli() {
  [ -z "${SENTRY_CLI:-}" ] || { echo "$SENTRY_CLI"; return 0; }
  case $(uname -s)-$(uname -m) in
    Linux-aarch64) sum=b6e49fca868a36d20da2ada1832a0ce2f9ac7012c128207518b09d6b6c991f4d ;;
    Linux-x86_64) sum=c958865f9d4000183509ea21b1f04925d5390de6d8d87386b9e69f2b305070c3 ;;
    *) return 1 ;;
  esac
  bin=${XDG_CACHE_HOME:-$HOME/.cache}/paperboat/sentry-cli-$version
  if ! echo "$sum  $bin" | sha256sum -c - >/dev/null 2>&1; then
    mkdir -p "${bin%/*}" &&
      download "https://github.com/getsentry/sentry-cli/releases/download/$version/sentry-cli-Linux-$(uname -m)" "$bin.part" &&
      echo "$sum  $bin.part" | sha256sum -c - >/dev/null &&
      chmod 755 "$bin.part" && mv "$bin.part" "$bin" || return 1
  fi
  echo "$bin"
}

has_maps() { [ -n "$(find "$static" "$server" -name '*.js.map' 2>/dev/null | head -n 1)" ]; }

# inject gives each script and its map one debug id; GlitchTip matches an event's frames to the uploaded map by it, so the
# browser and the server bundles need no url prefix. A script that has one keeps it. It rewrites the scripts in place, so it
# works on copies that replace the build only when all finished: a half-written script must never reach the host.
inject() {
  for d in static server; do
    [ -d "$build/$dist/$d" ] || continue
    { rm -rf "$build/$d.inject" && cp -a "$build/$dist/$d" "$build/$d.inject" &&
        SENTRY_DISABLE_UPDATE_CHECK=1 timeout 300 "$cli" sourcemaps inject "$build/$d.inject" >/dev/null; } ||
      { rm -rf "$build/static.inject" "$build/server.inject"; return 1; }
  done
  for d in static server; do
    [ ! -d "$build/$d.inject" ] || { rm -rf "$build/$dist/$d" && mv "$build/$d.inject" "$build/$dist/$d"; }
  done
}

keep() {
  has_maps || { echo "console-sourcemaps: the build has no source maps" >&2; return 1; }
  cli=$(sentry_cli) || { echo "console-sourcemaps: sentry-cli $version could not be installed" >&2; return 1; }
  inject || { echo "console-sourcemaps: sentry-cli could not inject debug ids" >&2; return 1; }
  mkdir -p "$1" && cp -a "$static" "$server" "$1/"
}

upload() {
  has_maps || { warn "the build has no source maps"; return 0; }
  url=${PB_GLITCHTIP_URL:-$(printf %s "${PAPERBOAT_SENTRY_DSN:-}" | sed -n 's#^https://[^@/]*@\([^/]*\)/.*#https://\1#p')}
  case $url in
    '') warn "no GlitchTip address (set PAPERBOAT_SENTRY_DSN in the console's env, or PB_GLITCHTIP_URL)"; return 0 ;;
  esac
  file=${PB_GLITCHTIP_TOKEN_FILE:-$HOME/.config/glitchtip/token}
  token=$(cat "$file" 2>/dev/null) || token=
  [ -n "$token" ] || { warn "no upload token in $file"; return 0; }
  case $(stat -L -c %a "$file") in
    *00) ;;
    *) warn "$file is open to other users (chmod 600 it)"; return 0 ;;
  esac
  cli=$(sentry_cli) || { warn "sentry-cli $version could not be installed"; return 0; }
  inject || { warn "sentry-cli could not inject debug ids"; return 0; }
  # '~' is Sentry's "any origin", not a home directory.
  # shellcheck disable=SC2088
  SENTRY_DISABLE_UPDATE_CHECK=1 SENTRY_URL=$url SENTRY_ORG=paperboat SENTRY_PROJECT=$project SENTRY_AUTH_TOKEN=$token \
    timeout 600 "$cli" sourcemaps upload --release "$release" --url-prefix '~/_next/static' "$static" ||
    { warn "the browser source map upload failed"; return 0; }
  [ ! -d "$server" ] || SENTRY_DISABLE_UPDATE_CHECK=1 SENTRY_URL=$url SENTRY_ORG=paperboat SENTRY_PROJECT=$project SENTRY_AUTH_TOKEN=$token \
    timeout 600 "$cli" sourcemaps upload --release "$release" "$server" ||
    { warn "the server source map upload failed"; return 0; }
  echo "console-sourcemaps: uploaded the source maps of $release"
}

if [ -n "${PB_SOURCEMAP_KEEP:-}" ]; then keep "$PB_SOURCEMAP_KEEP"; else upload; fi

served=$static
[ ! -d "$server" ] || served="$served $server"
[ ! -d "$build/public" ] || served="$served $build/public"
# shellcheck disable=SC2086 # two directories of a mktemp tree, no spaces
find $served -name '*.map' -delete
# shellcheck disable=SC2086
left=$(find $served -name '*.map')
[ -z "$left" ] || { echo "console-sourcemaps: source maps are still in the build, not deploying:" >&2; echo "$left" >&2; exit 1; }
