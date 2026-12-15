#!/usr/bin/env bash
# After the flows, whatever happened: stops the stack, keeps the server, edge and machine logs, removes the containers.
# The device logs (logcat) are saved by run-flows.sh before the emulator ends.
set -uo pipefail
out=${OUT:?}; stack=$out/stack
touch "$stack/android-stop"
for c in $(docker ps -a --format '{{.Names}}' | grep '^e2e-[ab]-'); do
  docker exec "$c" journalctl --no-pager -u 'paperboat*' >"$out/logs/${c%-*}.daemon.log" 2>&1 || true
done
for _ in $(seq 60); do kill -0 "$(cat "$out/stack.pid" 2>/dev/null)" 2>/dev/null || break; sleep 1; done
for f in server.log edge.log failed.txt; do cp "$stack/$f" "$out/logs/" 2>/dev/null; done
docker ps -aq --filter name='^e2e-' | xargs -r docker rm -f >/dev/null 2>&1
docker rm -f android-e2e-pg >/dev/null 2>&1
rm -rf "$out/stack.test" "$out/stack" "$out/certs"
exit 0
