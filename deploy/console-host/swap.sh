#!/bin/sh
# Moves the console to slot NEW without a gap (run on the console host by tools/console-prod.sh, after the slot's files are
# in place): start it beside the serving slot, wait until the proxy container reaches it, reload the proxy onto it, then
# stop the old one, which finishes its open requests. The same order as the server's upgrade (helper serve: both run, the
# proxy is reloaded, the old one drains). Until the reload nothing the users reach has changed, so a failure only stops NEW.
# Usage: swap.sh a|b    reads the proxy's configuration from Caddyfile.next beside the live Caddyfile
set -eu
new=$1
proxy=${PB_PROXY_DIR:-/opt/paperboat-proxy}
ct=${PB_PROXY_CONTAINER:-paperboat-proxy-1}
case $new in a) old=b port=3102 ;; b) old=a port=3103 ;; *) echo "usage: swap.sh a|b" >&2; exit 2 ;; esac
fail() { echo "console-prod: $1; the console that was serving still serves" >&2; systemctl stop "paperboat-console@$new" || true; exit 1; }
docker exec "$ct" printenv PAPERBOAT_CONSOLE_HOST PAPERBOAT_ADMIN_HOST >/dev/null ||
  { echo "console-prod: the proxy container has no PAPERBOAT_CONSOLE_HOST and PAPERBOAT_ADMIN_HOST: install console-host/compose.yaml with them in .env and run docker compose up -d" >&2; exit 1; }
systemctl restart "paperboat-console@$new"
n=0
until docker exec "$ct" wget -q -T 5 -O /dev/null "http://172.18.0.1:$port/api/version"; do
  n=$((n + 1)); [ $n -lt 30 ] || fail "slot $new did not answer the proxy on port $port (is the port open to pb0?)"
  sleep 1
done
# Written in place: the container mounts the file itself, and a renamed one would stay unseen.
cp "$proxy/Caddyfile" "$proxy/Caddyfile.previous"
sed "s/^\(\treverse_proxy 172\.18\.0\.1:\)310[23] /\1$port /" "$proxy/Caddyfile.next" > "$proxy/Caddyfile.slot"
grep -q "reverse_proxy 172.18.0.1:$port " "$proxy/Caddyfile.slot" || fail "the proxy configuration names no console slot"
cat "$proxy/Caddyfile.slot" > "$proxy/Caddyfile"
rm "$proxy/Caddyfile.slot" "$proxy/Caddyfile.next"
# An invalid configuration is refused by the reload and the running one stays.
docker exec "$ct" caddy reload --config /etc/caddy/Caddyfile --adapter caddyfile || {
  cat "$proxy/Caddyfile.previous" > "$proxy/Caddyfile"
  fail "the proxy refused its new configuration"
}
systemctl enable "paperboat-console@$new" >/dev/null 2>&1
systemctl disable "paperboat-console@$old" >/dev/null 2>&1 || true
systemctl stop "paperboat-console@$old"
echo "console-prod: slot $new serves"
