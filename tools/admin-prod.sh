#!/bin/sh
# Redeploys the production admin panel (on the console host, behind that host's Caddy) to origin/main.
#
# Builds a clean checkout of main on this machine (never the shared ~/paperboat tree), ships the build to the
# box, which installs the production dependencies for its own platform and starts the new build in the slot it is
# NOT serving from. A new slot that does not answer leaves the previous build running.
# The browser and server source maps go to the GlitchTip project `admin` (tools/console-sourcemaps.sh) and are removed from the build.
# Usage: tools/admin-prod.sh   (any worktree; PB_ADMIN_PROD_HOST overrides the ssh target, the `console_host` target)
# One-time setup on the box (not done by this script): the pbadmin user, /opt/paperboat-admin, /etc/paperboat-admin/admin.env,
# and a proxy route from the panel's origin to 172.18.0.1:3101.
set -eu
host=${PB_ADMIN_PROD_HOST:-$(python3 "$(dirname "$0")/device-smoke/dev_targets.py" console_host)}
[ -n "$host" ] || { echo "configure console_host in local development targets" >&2; exit 2; }
# One deploy at a time: two overlapping runs would pick the same free slot and the second would delete it while serving.
mkdir -p "$HOME/.config/paperboat-admin"
exec 9>"$HOME/.config/paperboat-admin/prod.lock"
flock -w 1800 9 || { echo "admin-prod: another deploy is still running" >&2; exit 1; }
dir=/opt/paperboat-admin
here=$(cd "$(dirname "$0")" && pwd)
repo=$(git -C "$here" rev-parse --show-toplevel)
git -C "$repo" fetch -q origin main
want=$(git -C "$repo" rev-parse FETCH_HEAD)
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT
# The workspace the panel builds in: its own files, the shared package, and every member's package.json, which the lock file covers.
# shellcheck disable=SC2046 # paths of the repository, no spaces
git -C "$repo" archive "$want" admin packages package.json bun.lock console/patches server/docs/openapi.json \
  $(git -C "$repo" ls-tree -r --name-only "$want" | grep -E '^[^/]+/package\.json$') | tar -x -C "$build"
old=$(ssh "$host" "sed -n 's/^NEXT_DIST_DIR=//p' $dir/slot.env 2>/dev/null" || true)
case $old in .next-a) new=.next-b ;; *) new=.next-a ;; esac
cd "$build"
bun install --frozen-lockfile --filter ./admin
cd admin
# Error reports: the DSN is the host's own (its admin.env), read here only to build it into the browser bundle; the build names its
# release by the commit. Source maps are built for the upload below and never reach the host.
dsn=$(ssh "$host" "sed -n 's/^NEXT_PUBLIC_SENTRY_DSN=//p' /etc/paperboat-admin/admin.env" | tr -d '"'"'")
# The Stripe dashboard customers are opened in (test or live) is the host's own too; unset, the panel shows the id alone.
stripe=$(ssh "$host" "sed -n 's/^NEXT_PUBLIC_STRIPE_DASHBOARD_URL=//p' /etc/paperboat-admin/admin.env" | tr -d '"'"'")
NEXT_PUBLIC_STRIPE_DASHBOARD_URL=$stripe NEXT_PUBLIC_SENTRY_DSN=$dsn SENTRY_RELEASE=$want PB_ADMIN_SOURCE_MAPS=1 NEXT_DIST_DIR=$new bun run build
NEXT_PUBLIC_SENTRY_DSN=$dsn PB_SOURCEMAP_PROJECT=admin sh "$here/console-sourcemaps.sh" "$build/admin" "$new" "$want"
cd "$build"
ssh "$host" "rm -rf $dir/admin/$new"
rsync -aR --exclude "$new/cache" package.json bun.lock ./*/package.json packages/*/package.json console/patches admin/next.config.ts admin/public "admin/$new" "$host:$dir/"
rsync -a "$here/../deploy/paperboat-admin.service" "$host:/etc/systemd/system/paperboat-admin.service"
ssh "$host" "set -eu
  cd $dir
  chown -R pbadmin:pbadmin .
  runuser -u pbadmin -- env HOME=$dir bun install --production --frozen-lockfile --filter ./admin
  systemctl daemon-reload
  systemctl enable paperboat-admin >/dev/null 2>&1
  point() { printf 'NEXT_DIST_DIR=%s\n' \"\$1\" > slot.env; systemctl restart paperboat-admin; }
  point $new
  for _ in \$(seq 30); do
    curl -fsS -o /dev/null --max-time 5 http://172.18.0.1:3101/login 2>/dev/null && { echo 'admin-prod: serving $new at ${want%${want#???????}}'; exit 0; }
    sleep 1
  done
  echo 'admin-prod: $new did not answer; back on ${old:-nothing}' >&2
  [ -n '$old' ] && point '$old'
  exit 1"
