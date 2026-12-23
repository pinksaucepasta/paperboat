#!/bin/sh
# Redeploys the production console (its own host, behind that host's Caddy) to origin/main.
#
# The build runs on a GitHub runner (.github/workflows/release.yml, action console-build: Go for the terminal WASM, then next build) into
# the slot (a or b, a folder and a port each) the host is NOT serving from; the host installs the production dependencies for
# its own platform and moves to the new slot without a gap (deploy/console-host/swap.sh). A new slot that does not answer
# leaves the previous build running.
# Browser source maps go to GlitchTip from this machine and never to the host (tools/console-sourcemaps.sh).
# Usage: tools/console-prod.sh   (any worktree; PB_CONSOLE_PROD_HOST overrides the ssh target, the `console_host` target;
# PB_CONSOLE_COMMIT=<40-hex commit on origin/main> builds that commit instead of the tip of main, as a release does)
set -eu
host=${PB_CONSOLE_PROD_HOST:-$(python3 "$(dirname "$0")/device-smoke/dev_targets.py" console_host)}
[ -n "$host" ] || { echo "configure console_host in local development targets" >&2; exit 2; }
command -v gh >/dev/null || { echo "console-prod: gh is required" >&2; exit 2; }
# One deploy at a time: two overlapping runs would pick the same free slot and the second would delete it while serving.
mkdir -p "$HOME/.config/paperboat-console"
exec 9>"$HOME/.config/paperboat-console/prod.lock"
flock -w 1800 9 || { echo "console-prod: another deploy is still running" >&2; exit 1; }
dir=/opt/paperboat-console
here=$(cd "$(dirname "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
git -C "$repo" fetch -q origin main
want=$(git -C "$repo" rev-parse FETCH_HEAD)
if [ -n "${PB_CONSOLE_COMMIT:-}" ]; then
  printf %s "$PB_CONSOLE_COMMIT" | grep -Eq '^[0-9a-f]{40}$' && git -C "$repo" merge-base --is-ancestor "$PB_CONSOLE_COMMIT" FETCH_HEAD \
    || { echo "console-prod: PB_CONSOLE_COMMIT must be a 40-hex commit on origin/main" >&2; exit 2; }
  want=$PB_CONSOLE_COMMIT
fi
# Slot a serves whenever it runs (console-host/Caddyfile).
case $(ssh "$host" "systemctl is-active paperboat-console@a || true") in
  active | activating | reloading) slot=b ;;
  "") echo "console-prod: could not read the serving slot from $host" >&2; exit 1 ;;
  *) slot=a ;;
esac
new=.next-$slot
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# The browser-public build values (NEXT_PUBLIC_*) of the host's console.env; nothing else of it leaves the host.
public() { ssh "$host" "sed -n 's/^$1=//p' /etc/paperboat-console/console.env" | tr -d '"'"'"; }
nonce="$(printf %.7s "$want")-$(date +%s)-$$"
dsn=$(public NEXT_PUBLIC_SENTRY_DSN)
gh workflow run release.yml --ref main -f action=console-build -f commit="$want" -f slot="$new" -f nonce="$nonce" \
  -f posthog_key="$(public NEXT_PUBLIC_POSTHOG_KEY)" -f posthog_host="$(public NEXT_PUBLIC_POSTHOG_HOST)" \
  -f sentry_dsn="$dsn" -f source_maps=true \
  -f docs_url="$(public NEXT_PUBLIC_PAPERBOAT_DOCS_URL)" -f support_email="$(public NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL)"
run=
for _ in $(seq 60); do
  run=$(gh run list --workflow release.yml --event workflow_dispatch --limit 20 --json databaseId,displayTitle \
    --jq "first(.[] | select(.displayTitle == \"Console build $nonce\") | .databaseId)" 2>/dev/null || true)
  [ -n "$run" ] && break
  sleep 5
done
[ -n "$run" ] || { echo "console-prod: the dispatched build did not appear; nothing was deployed" >&2; exit 1; }
echo "console-prod: building ${want%${want#???????}} into $new (run $run)"
timeout 1800 gh run watch "$run" --exit-status >/dev/null || { echo "console-prod: build run $run failed; the serving slot keeps running" >&2; exit 1; }
gh run download "$run" -n console-build -D "$work"
mkdir "$work/c" && tar -xzf "$work/console-build.tgz" -C "$work/c"
# Uploads the browser source maps to GlitchTip and removes them from the build; a failed upload only warns.
NEXT_PUBLIC_SENTRY_DSN=$dsn sh "$here/console-sourcemaps.sh" "$work/c" "$new" "$want"
cd "$work/c"
port=$([ $slot = a ] && echo 3102 || echo 3103)
ssh "$host" "install -d -o pbconsole -g pbconsole $dir $dir/$slot"
rsync -a --delete --exclude node_modules --exclude '.next-*/cache' "$new" package.json bun.lock bunfig.toml next.config.ts patches public "$host:$dir/$slot/"
rsync -a "$here/../deploy/paperboat-console@.service" "$host:/etc/systemd/system/"
rsync -a "$here/../deploy/console-host/Caddyfile" "$host:/opt/paperboat-proxy/Caddyfile.next"
ssh "$host" "set -eu
  cd $dir/$slot
  printf 'PORT=%s\nNEXT_DIST_DIR=%s\n' $port $new > slot.env
  chown -R pbconsole:pbconsole .
  runuser -u pbconsole -- env HOME=$dir bun install --production --frozen-lockfile
  systemctl daemon-reload"
ssh "$host" "sh -s $slot" < "$here/../deploy/console-host/swap.sh"
echo "console-prod: serving $slot at ${want%${want#???????}}"
