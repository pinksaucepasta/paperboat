#!/usr/bin/env bash
# The console, admin and core server images as a self-hoster gets them (the `release` CI job, tools/release/release-rehearsal.sh):
# built for amd64, started, asked for their sign-in page and public settings, and stopped. Then the core server runs with a
# new database, its owner signs up, and every page of both apps is opened against it (tools/ci/core-web-pages.mjs). The
# `core-web` job of every full run; the `release` job too. Usage: tools/ci/web-images.sh
set -euo pipefail
repo=$(cd "$(dirname "$0")/../.." && pwd)
commit=$(git -C "$repo" rev-parse HEAD)
fail() { echo "WEB IMAGES FAILED: $*" >&2; docker logs "${name:-none}" 2>&1 | tail -40 >&2 || true; exit 1; }
args=(--build-arg PAPERBOAT_VERSION=2026.01.01.1 --build-arg PAPERBOAT_COMMIT="$commit")

# shadcn's files stay as its registry ships them.
(export LC_ALL=C; cd "$repo/packages/ui/components/ui" && sha256sum -- *) | diff "$repo/packages/ui/shadcn.sha256" - >&2 ||
  fail "a file in packages/ui/components/ui is not shadcn's: put the look in a wrapper, packages/ui/components/<name>.tsx. After taking a newer registry version: (cd packages/ui/components/ui && LC_ALL=C sha256sum -- * > ../../shadcn.sha256)"

# The three builds are most of the job's time: at once.
docker build -q -t web-test-core "${args[@]}" --build-arg PAPERBOAT_EDITION=core -f "$repo/server/deploy/Dockerfile" "$repo" >/dev/null & builds=($!)
for app in console admin; do
  docker build -q -t "web-test-$app" "${args[@]}" -f "$repo/$app/deploy/Dockerfile" "$repo" >/dev/null & builds+=($!)
done
for build in "${builds[@]}"; do wait "$build" || fail "an image does not build"; done
grep -qw PAPERBOAT_DOMAIN <<<"$(docker run --rm web-test-core /usr/local/bin/paperboat-server settings)" || fail "the core server does not name its settings"
docker build -q "${args[@]}" -f "$repo/server/deploy/Dockerfile" "$repo" >/dev/null 2>&1 && fail "a server image was built without an edition"

for app in console admin; do
  name=web-test-$app
  port=$([ $app = console ] && echo 3100 || echo 3200)
  [ "$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$name")" = "$commit" ] || fail "$app has no revision label"
  # The source maps for the tracker pbh runs: beside the served folder, and of exactly the scripts in it.
  docker run --rm --entrypoint sh "$name" -c "test -z \"\$(find .next -name '*.map' -print -quit)\" && cd /app/sourcemaps && test -n \"\$(find static -name '*.js.map' -print -quit)\" &&
    find static server -name '*.js' -type f -print0 | xargs -0 sha256sum >/tmp/sums && cd /app/$app/.next && sha256sum --check --quiet --strict /tmp/sums &&
    echo $app source maps: \$(find /app/sourcemaps -type f | wc -l) files, \$(du -sh /app/sourcemaps | cut -f1)" || fail "$app: the source maps are missing, served or not those of its scripts"
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker run -d --name "$name" -p 127.0.0.1::$port \
    -e PAPERBOAT_SERVER_URL=https://api.example.test -e WORKOS_CLIENT_ID=client_test -e WORKOS_REDIRECT_URI=https://console.example.test/auth/callback \
    -e ADMIN_PAPERBOAT_SERVER_URL=https://api.example.test -e ADMIN_ORIGIN=https://admin.example.test \
    -e PAPERBOAT_SENTRY_DSN=https://publickey@errors.example.test/1 -e PAPERBOAT_CONSOLE_CLIENT_IP_KEY=never-sent-to-a-browser "$name" >/dev/null
  url=http://$(docker port "$name" $port | head -n1)
  for _ in $(seq 60); do curl -fsS -o /dev/null --max-time 5 "$url/runtime-config.js" 2>/dev/null && break; sleep 1; done
  config=$(curl -fsS -D config.headers "$url/runtime-config.js") || fail "$app does not answer /runtime-config.js"
  grep -qF 'https://publickey@errors.example.test/1' <<<"$config" || fail "$app: the settings lack the value given at run: $config"
  grep -qF never-sent <<<"$config" && fail "$app: a secret is in the public settings"
  grep -qi '^cache-control: private, no-cache' config.headers || fail "$app: wrong Cache-Control: $(cat config.headers)"
  etag=$(sed -n 's/^etag: *//Ip' config.headers | tr -d '\r')
  [ "$(curl -s -o /dev/null -w '%{http_code}' -H "If-None-Match: $etag" "$url/runtime-config.js")" = 304 ] || fail "$app: the ETag is not honoured"
  if [ $app = console ]; then
    # Signing in starts at /auth/sign-in; with no server behind it the console's own failure page answers.
    page=/auth/failed
    [ "$(curl -s -o /dev/null -w '%{http_code}' "$url/auth/sign-in")" = 302 ] || fail "console: /auth/sign-in does not redirect"
  else
    page=/login
    curl -fsSI "$url$page" | grep -i '^content-security-policy:' | grep -qF "connect-src 'self' https://errors.example.test;" ||
      fail "admin: the policy does not allow this installation's error tracker: $(curl -sI "$url$page")"
  fi
  html=$(curl -fsS "$url$page") || fail "$app does not answer $page"
  grep -qF '<script src="/runtime-config.js">' <<<"$html" || fail "$app: the page does not load the settings"
  [ "$(docker exec "$name" id -u)" != 0 ] || fail "$app runs as root"
  start=$(date +%s); docker stop -t 30 "$name" >/dev/null
  [ $(($(date +%s) - start)) -le 10 ] || fail "$app took more than 10 s to stop after SIGTERM"
  docker rm "$name" >/dev/null
done
rm -f config.headers

# The core server on a new database, both apps in front of it, on this machine's own ports.
cleanup() {
  docker rm -f web-test-db web-test-server web-test-console web-test-admin >/dev/null 2>&1 || true
  [ -z "${silent:-}" ] || kill "$silent" 2>/dev/null || true
}
trap cleanup EXIT
cleanup
# Both apps report to a tracker that takes every connection and never answers: nothing below may wait for it.
node -e 'require("net").createServer((s) => { s.on("error", () => {}).resume(); console.log("connected") }).listen(9443, "127.0.0.1")' >silent-tracker.log & silent=$!
tracker=(--add-host errors.example.test:127.0.0.1 -e PAPERBOAT_SENTRY_DSN=https://publickey@errors.example.test:9443/1 -e PAPERBOAT_SENTRY_TRACES_SAMPLE_RATE=1)
docker run -d --name web-test-db -p 127.0.0.1:5442:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=core postgres:17 >/dev/null
name=web-test-db
for _ in $(seq 60); do docker exec web-test-db pg_isready -h 127.0.0.1 -U postgres -d core -q 2>/dev/null && break; sleep 1; done
console=http://localhost:3100 admin=http://localhost:3200
server=(--network host --tmpfs /state:mode=0700 -e PAPERBOAT_STATE_DIRECTORY=/state -e PAPERBOAT_ENV=development
  -e PAPERBOAT_DOMAIN=example.test -e PAPERBOAT_RELEASE_BASE_URL=https://releases.example.test
  -e "PAPERBOAT_DATABASE_DSN=postgres://postgres:postgres@127.0.0.1:5442/core?sslmode=disable"
  -e PAPERBOAT_PUBLIC_BASE_URL=http://localhost:8080 -e PAPERBOAT_BROWSER_LOGIN_ORIGIN=$console -e PAPERBOAT_ADMIN_ORIGIN=$admin
  -e PAPERBOAT_OPERATOR_EMAIL=owner@example.test)
name=web-test-server
docker run -d --name web-test-server "${server[@]}" web-test-core sh -c 'paperboat-server migrate && exec paperboat-server serve' >/dev/null
for _ in $(seq 90); do curl -fsS -o /dev/null --max-time 5 http://127.0.0.1:8080/readyz 2>/dev/null && break; sleep 1; done # ready some moments after it answers
curl -fsS -o /dev/null --max-time 5 http://127.0.0.1:8080/readyz || fail "the core server does not answer /readyz"
start=$(date +%s)
docker run -d --name web-test-console --network host "${tracker[@]}" -e PORT=3100 -e PAPERBOAT_SERVER_URL=http://127.0.0.1:8080 \
  -e WORKOS_REDIRECT_URI=$console/auth/callback web-test-console >/dev/null
docker run -d --name web-test-admin --network host "${tracker[@]}" -e PORT=3200 -e ADMIN_PAPERBOAT_SERVER_URL=http://127.0.0.1:8080 \
  -e ADMIN_ORIGIN=$admin web-test-admin >/dev/null
for url in $console/runtime-config.js $admin/runtime-config.js; do
  for _ in $(seq 60); do curl -fsS -o /dev/null --max-time 5 "$url" 2>/dev/null && break; sleep 1; done
done
echo "both apps answer after $(($(date +%s) - start)) s with a silent error tracker"
[ $(($(date +%s) - start)) -le 30 ] || fail "the console and the admin panel start slowly while the error tracker is silent"
link=$(docker exec web-test-server paperboat-server admin link | head -n1) || fail "no admin link"
if [ -z "${PW_MODULE:-}" ]; then
  npm install --silent --prefix /tmp/pw playwright-core@1.65.1
  node /tmp/pw/node_modules/playwright-core/cli.js install --with-deps chromium >/tmp/pw-install.log 2>&1 || tail -n 20 /tmp/pw-install.log
  export PW_MODULE=/tmp/pw/node_modules/playwright-core/index.mjs
fi
if ! LINK=$link CONSOLE=$console ADMIN=$admin timeout 600 node "$repo/tools/ci/core-web-pages.mjs"; then
  docker logs web-test-console 2>&1 | tail -20 >&2
  fail "a page of the console or the admin panel does not open cleanly against the core server"
fi
grep -q connected silent-tracker.log || fail "neither app's server reported to the silent tracker, so nothing was proven about it"
rm -f silent-tracker.log
echo "WEB IMAGES PASSED"
