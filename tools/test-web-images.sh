#!/usr/bin/env bash
# The console, admin and core server images as a self-hoster gets them (the `release` CI job, tools/release-rehearsal.sh):
# built for amd64, started, asked for their sign-in page and public settings, and stopped. Usage: tools/test-web-images.sh
set -euo pipefail
repo=$(cd "$(dirname "$0")/.." && pwd)
commit=$(git -C "$repo" rev-parse HEAD)
fail() { echo "WEB IMAGES FAILED: $*" >&2; docker logs "${name:-none}" 2>&1 | tail -40 >&2 || true; exit 1; }
args=(--build-arg PAPERBOAT_VERSION=2026.01.01.1 --build-arg PAPERBOAT_COMMIT="$commit")

docker build -q -t web-test-core "${args[@]}" --build-arg PAPERBOAT_EDITION=core -f "$repo/server/deploy/Dockerfile" "$repo" >/dev/null
grep -qw PAPERBOAT_DOMAIN <<<"$(docker run --rm web-test-core /usr/local/bin/paperboat-server settings)" || fail "the core server does not name its settings"
docker build -q "${args[@]}" -f "$repo/server/deploy/Dockerfile" "$repo" >/dev/null 2>&1 && fail "a server image was built without an edition"

for app in console admin; do
  name=web-test-$app
  port=$([ $app = console ] && echo 3100 || echo 3200)
  docker build -q -t "$name" "${args[@]}" -f "$repo/$app/Dockerfile" "$repo" >/dev/null || fail "$app does not build"
  [ "$(docker image inspect -f '{{index .Config.Labels "org.opencontainers.image.revision"}}' "$name")" = "$commit" ] || fail "$app has no revision label"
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
echo "WEB IMAGES PASSED"
