#!/bin/sh
# console-host/swap.sh against the Caddy that the console host runs (policy CI job; needs docker): requests sent without a
# pause while the console moves a -> b -> a are all answered, and a new slot that does not start, or a configuration that the
# proxy refuses, leaves the serving one. The slots are `caddy respond` servers; systemctl is a stand-in that starts and stops them.
set -eu
cd "$(dirname "$0")"
image=$(sed -n 's/^    image: \(caddy:2@sha256:[0-9a-f]\{64\}\)$/\1/p' console-host/compose.yaml)
[ -n "$image" ] || { echo "test_console_swap: FAIL: compose.yaml pins no caddy image" >&2; exit 1; }
work=$(mktemp -d)
export PB_PROXY_CONTAINER=console-swap-test-$$ PB_PROXY_DIR="$work/proxy"
ct=$PB_PROXY_CONTAINER
trap 'docker rm -f "$ct" >/dev/null 2>&1; rm -rf "$work"' EXIT
fail() { echo "test_console_swap: FAIL: $1" >&2; docker logs "$ct" 2>&1 | tail -5 >&2; exit 1; }
mkdir "$work/bin" "$PB_PROXY_DIR"
chmod 755 "$work" "$PB_PROXY_DIR"
cp console-host/Caddyfile "$PB_PROXY_DIR/Caddyfile"
cat > "$work/bin/systemctl" <<'S'
#!/bin/sh
port=$(case $2 in *@a) echo 3102 ;; *) echo 3103 ;; esac)
case $1 in
  restart) [ -e "$(dirname "$0")/broken" ] || docker exec -d "$PB_PROXY_CONTAINER" caddy respond --listen "172.18.0.1:$port" --body "slot $port" ;;
  stop) docker exec "$PB_PROXY_CONTAINER" pkill -f "respond --listen 172.18.0.1:$port" || true ;;
esac
S
printf '#!/bin/sh\n' > "$work/bin/sleep" # the 30 tries of a dead slot, without the waiting
chmod +x "$work/bin/systemctl" "$work/bin/sleep"
docker run -d --name "$ct" --network none --cap-add NET_ADMIN -v "$PB_PROXY_DIR/Caddyfile:/etc/caddy/Caddyfile:ro" \
  -e PAPERBOAT_CONSOLE_HOST=http://console.example.test -e PAPERBOAT_ADMIN_HOST=http://admin.example.test \
  --entrypoint sh "$image" -c 'ip addr add 172.18.0.1/32 dev lo && echo "127.0.0.1 console.example.test" >> /etc/hosts &&
    exec caddy run --config /etc/caddy/Caddyfile --adapter caddyfile' >/dev/null
swap() { cp console-host/Caddyfile "$PB_PROXY_DIR/Caddyfile.next"; PATH="$work/bin:$PATH" sh console-host/swap.sh "$1"; }
serving() { docker exec "$ct" wget -q -T 5 -O - http://console.example.test/ 2>/dev/null || true; }
i=0; until docker exec "$ct" wget -q -O /dev/null http://127.0.0.1:2019/config/; do i=$((i + 1)); [ $i -lt 50 ] || fail "caddy did not start"; sleep 0.2; done
swap a
[ "$(serving)" = "slot 3102" ] || fail "slot a does not serve: $(serving)"
docker exec -d "$ct" sh -c 'while [ ! -e /tmp/end ]; do wget -q -T 5 -O - http://console.example.test/ >> /tmp/answers 2>&1 || echo LOST >> /tmp/answers; echo >> /tmp/answers; done'
sleep 1; swap b; sleep 1
[ "$(serving)" = "slot 3103" ] || fail "slot b does not serve: $(serving)"
swap a; sleep 1
docker exec "$ct" touch /tmp/end
reloaded() { docker logs "$ct" 2>&1 | grep -q '"load complete"'; }
if reloaded; then fail "a swap with an unchanged configuration reloaded the proxy"; fi
answers=$(docker exec "$ct" sort /tmp/answers | uniq -c)
for want in "slot 3102" "slot 3103"; do echo "$answers" | grep -q "$want" || fail "no request reached $want: $answers"; done
if echo "$answers" | grep -qE 'LOST|wget|Bad'; then fail "requests were lost during the swaps: $answers"; fi
touch "$work/bin/broken"
if swap b 2>"$work/err"; then fail "a slot that never answers was accepted"; fi
[ "$(serving)" = "slot 3102" ] || fail "a dead new slot took the console down: $(cat "$work/err")"
rm "$work/bin/broken"
echo "# changed" >> "$PB_PROXY_DIR/Caddyfile" # the host's differs from the repository's
swap a
reloaded || fail "a changed configuration was not loaded"
[ "$(serving)" = "slot 3102" ] || fail "a changed configuration took the console down"
sed 's/keepalive 4s/keepalive nonsense/' console-host/Caddyfile > "$PB_PROXY_DIR/Caddyfile.next"
if PATH="$work/bin:$PATH" sh console-host/swap.sh b 2>"$work/err"; then fail "a broken proxy configuration was accepted"; fi
[ "$(serving)" = "slot 3102" ] || fail "a broken proxy configuration took the console down: $(cat "$work/err")"
cmp -s console-host/Caddyfile "$PB_PROXY_DIR/Caddyfile" || fail "the refused configuration was kept"
echo "test_console_swap: ok ($(echo "$answers" | grep -c slot) slots answered every request)"
