#!/usr/bin/env bash
# Starts the stack of the Android end-to-end job (.github/workflows/mobile.yml, job e2e) in the background and returns
# at once, so the emulator can boot while pb, the edge and the relay build.
#
# The stack is server/internal/app TestE2EAndroidStack: TestE2ECore's server, managed edge (Pebble certificates) and two
# paired machines in systemd containers (e2e-a, e2e-b), kept running. It writes $OUT/stack/ready.json when it is up (or
# failed.txt when it is not) and stops when $OUT/stack/android-stop exists. Needs docker, go (.go-version), sudo.
set -uo pipefail
cd "$(dirname "$0")/../.." || exit 2
out=${OUT:?OUT is the output directory}
stack=$out/stack
mkdir -p "$out/logs" "$stack"

echo "127.0.0.1 e2e-server.example.test" | sudo tee -a /etc/hosts >/dev/null # the edge's control client dials the server by name
sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80 >/dev/null              # the edge serves HTTP and HTTPS on 80 and 443
docker rm -f android-e2e-pg >/dev/null 2>&1
docker run -d --name android-e2e-pg -p 5432:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=e2e_test postgres:17 >/dev/null
for _ in $(seq 60); do docker exec android-e2e-pg pg_isready -U postgres -d e2e_test -q 2>/dev/null && break; sleep 1; done
export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/e2e_test?sslmode=disable'

# setsid: the stack outlives this step and is stopped by collect.sh
setsid nohup bash -c '
  cd server && go test -c -o "$1/stack.test" ./internal/app || { echo "the stack test did not compile" >"$2/failed.txt"; exit 1; }
  cd internal/app && exec env PAPERBOAT_E2E_ANDROID_DIR="$2" "$1/stack.test" -test.run "^TestE2EAndroidStack\$" -test.v -test.timeout 55m
' _ "$out" "$stack" >"$out/logs/stack.log" 2>&1 </dev/null &
echo $! >"$out/stack.pid"
echo "stack starting (pid $(cat "$out/stack.pid")); log $out/logs/stack.log"
