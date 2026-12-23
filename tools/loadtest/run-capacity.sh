#!/bin/bash
# Do N machines fit on these hosts? PostgreSQL and the server run in containers limited to the CPU and memory of the hosts under
# test (default: Hetzner CX23 and CX33); the simulated machines and edges run beside them (server/internal/app/load_capacity_test.go).
#
#   tools/loadtest/run-capacity.sh <app.load.test> [machines]    default 10000
#
# Env: DB_CPUS 2, DB_MEMORY 4g, SERVER_CPUS 4, SERVER_MEMORY 8g, PAPERBOAT_FLEET_ACCOUNTS 5000, PAPERBOAT_FLEET_SECONDS 60 (window),
# PAPERBOAT_CAPACITY_RESTART=0 leaves the restart out, PAPERBOAT_CAPACITY_MAINTENANCE=1 measures maintenance mode going on and off instead of the busy hour, PAPERBOAT_CAPACITY_REST_ONLY=1 stops after the time at rest
# (900 seconds of it cover a whole checkpoint interval), PAPERBOAT_CAPACITY_FEATURES=1 measures each activity of the busy hour alone too, PAPERBOAT_CAPACITY_PLANS=1 prints the plans of slow statements at the end. Throwaway hosts only.
set -euo pipefail
BIN=$(readlink -f "${1:?path to app.load.test}"); export PAPERBOAT_FLEET_MACHINES=${2:-10000}
PG=paperboat-capacity-pg SERVER=paperboat-capacity-server LISTEN=127.0.0.1:18480
PASS=$(head -c 18 /dev/urandom | base64 | tr -dc A-Za-z0-9)
EDGE=$(mktemp -d)
cleanup() { docker rm -f $SERVER $PG >/dev/null 2>&1 || true; }
trap 'cleanup; rm -rf "$EDGE"' EXIT; cleanup
sudo sysctl -qw net.ipv4.ip_local_port_range="10000 65535" net.core.somaxconn=8192 || true
# The test answers for the edges on 127.0.0.1:443, with a certificate only this server trusts.
sudo sysctl -qw net.ipv4.ip_unprivileged_port_start=443
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=fleet-edge -addext "subjectAltName=DNS:*.runtime.example.test" -keyout "$EDGE/key.pem" -out "$EDGE/cert.pem" 2>/dev/null
export PAPERBOAT_FLEET_EDGE_CERT=$EDGE/cert.pem PAPERBOAT_FLEET_EDGE_KEY=$EDGE/key.pem
sudo prlimit --pid $$ --nofile=200000:200000 || true
# The database settings are the live ones.
docker run -d --name $PG --cpus "${DB_CPUS:-2}" --memory "${DB_MEMORY:-4g}" -p 127.0.0.1:55434:5432 -e POSTGRES_PASSWORD="$PASS" -e POSTGRES_DB=paperboat_fleet_test postgres:17 \
  -c max_connections=100 -c shared_buffers=768MB -c work_mem=8MB -c effective_cache_size=2GB -c random_page_cost=1.1 -c max_wal_size=2GB -c wal_compression=zstd -c checkpoint_timeout=15min \
  -c max_locks_per_transaction=256 -c shared_preload_libraries=pg_stat_statements,auto_explain -c pg_stat_statements.track=top -c pg_stat_statements.track_planning=on >/dev/null
until docker logs $PG 2>&1 | grep -q "init process complete" && docker exec $PG pg_isready -q -U postgres; do sleep 1; done
psql() { docker exec -i $PG psql -U postgres -d paperboat_fleet_test -qAt -F' | ' "$@"; }
psql -c "CREATE EXTENSION pg_stat_statements"
export PAPERBOAT_PERF_DATABASE_DSN="postgres://postgres:$PASS@127.0.0.1:55434/paperboat_fleet_test?sslmode=disable&application_name=capacity"
docker run -d --name $SERVER --network host --cpus "${SERVER_CPUS:-4}" --memory "${SERVER_MEMORY:-8g}" --ulimit nofile=200000:200000 -v "$BIN":/app.test:ro -v "$EDGE/cert.pem":/edge.pem:ro -e SSL_CERT_FILE=/edge.pem \
  -e PAPERBOAT_PERF_DATABASE_DSN="${PAPERBOAT_PERF_DATABASE_DSN%&application_name=capacity}" -e PAPERBOAT_FLEET_LISTEN=$LISTEN debian:stable-slim \
  /app.test -test.run '^TestFleetServe$' -test.v -test.timeout 6h >/dev/null
for _ in $(seq 1 180); do curl -fs "http://$LISTEN/healthz" >/dev/null 2>&1 && break; sleep 1; done
curl -fs "http://$LISTEN/healthz" >/dev/null || { docker logs $SERVER 2>&1 | tail -20; exit 1; }
export PAPERBOAT_FLEET_URL=http://$LISTEN PAPERBOAT_CAPACITY_SERVER=$SERVER PAPERBOAT_FLEET_PG_CONTAINER=$PG
"$BIN" -test.run '^TestCapacityRun$' -test.v -test.timeout 40m || status=$?
psql -c "SELECT 'STATEMENT',calls,round(total_exec_time::numeric/1000,1),round(mean_exec_time::numeric,2),left(regexp_replace(query,'\s+',' ','g'),150) FROM pg_stat_statements ORDER BY total_exec_time DESC LIMIT 30"
psql -c "SELECT 'TABLE',relname,n_live_tup,pg_total_relation_size(relid)/1024 FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC LIMIT 15"
[ -z "${PAPERBOAT_CAPACITY_PLANS:-}" ] || docker logs --since 180s $PG 2>&1 | grep -v "checkpoint" | tail -c 4000000
exit "${status:-0}"
