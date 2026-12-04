#!/usr/bin/env bash
# Runs on a CircleCI machine (.circleci/config.yml, job `test`): one module's checks, the same steps as the `go`, `console`,
# `admin`, `smoke` and `e2e` jobs of .github/workflows/test.yml (keep the two in step). Started by tools/circle-test.sh.
#   MODULE=<module> RUN=<go test -run pattern> COUNT=<go test -count> tools/circle-job.sh
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD module=${MODULE:?} RUN=${RUN:-} COUNT=${COUNT:-1}
events=$root/gotest-events; mkdir -p "$events"
export GOTEST_EVENTS=$events PATH=/usr/local/go/bin:$HOME/.bun/bin:$PATH
step() { printf '\n=== %s ===\n' "$*"; }

install_go() {
  local v; v=$(awk '$1 == "go" {print $2; exit}' go.work)
  curl -fsSL "https://go.dev/dl/go$v.linux-amd64.tar.gz" | sudo tar -xz -C /usr/local
  go version
}

go_module() {
  local pg=false run=() v=()
  [ "$module" = server ] || [ "$module" = edge ] && pg=true
  [ -z "$RUN" ] || { run=(-run "$RUN"); v=(--verbose); }
  install_go
  if $pg; then
    docker run -d --name pg -p 5432:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=lane_test postgres:17 >/dev/null
    sudo apt-get update -qq && sudo apt-get install -y -qq --no-install-recommends postgresql-client >/dev/null
    until PGPASSWORD=postgres pg_isready -h localhost -U postgres -q; do sleep 1; done
    export PGPASSWORD=postgres
    export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/lane_test?sslmode=disable&statement_timeout=600000'
  fi
  cd "$root/$module"
  [ "$module" != shared ] || ../tools/check-shared-imports.sh
  step "go vet"; go vet ./...
  if [ -z "$RUN" ]; then
    if [ "$module" = server ]; then
      step "server policy checks and static analysis"
      sudo apt-get install -y -qq --no-install-recommends python3-yaml python3-cryptography ripgrep >/dev/null
      /usr/bin/python3 -m unittest discover -s ../.github/tests -p 'test_*.py'
      make policy-checks static-analysis
    else
      step "source policy and static analysis"
      sudo apt-get install -y -qq --no-install-recommends ripgrep >/dev/null
      ../tools/verify-source-policy.sh "$module"; ../tools/verify-static-analysis.sh "$module"
    fi
  fi
  if [ "$module" = server ]; then
    (cd ../helper && CGO_ENABLED=0 go build -o /tmp/pbh ./cmd/pbh); export PBH_TEST_BINARY=/tmp/pbh
  fi
  report() { python3 "$root/tools/gotest-json.py" --save "$events/$1.jsonl" "${v[@]}"; }
  failed=0
  step "go test -race"
  go test -json -race -count="$COUNT" -timeout 30m -exec "$root/tools/pg-test-exec.sh" "${run[@]}" ./... | report main || failed=1
  [ "$module" != server ] || server_extras report || failed=1
  [ "$module" != cli ] || cli_extras || failed=1
  [ "$module" != edge ] || [[ -n $RUN && $RUN != *Drain* ]] || {
    step "browser terminal drain across updates"
    (cd ../cli && go test -c -o /tmp/drain-machine.test ./cmd/browserterminal-wasm)
    PAPERBOAT_DRAIN_MACHINE_TEST_BINARY=/tmp/drain-machine.test go test -json -race -count=1 -timeout 10m \
      -run '^TestBrowserTerminalDrainAcrossUpdates$' ./internal/runtime | report drain || failed=1; }
  [ "$module" != helper ] || [[ -n $RUN && $RUN != *DockerEdge* ]] || {
    step "docker edge handover"
    docker pull alpine:3.21 >/dev/null
    PAPERBOAT_TEST_DOCKER_BASE_IMAGE=alpine:3.21 go test -json -race -count=1 -timeout 10m \
      -run '^(TestDockerEdgeInstallHandsOverWithoutStoppingTheServingContainer|TestDockerEdgeOnlyUpgradeAdoptsRelayAndHandsOverEdge)$' \
      ./internal/containers | report docker-handover || failed=1; }
  return $failed
}

server_extras() {
  local report=$1 failed=0 t n=0 tests
  if [ -z "$RUN" ] || [[ $RUN == *PgBouncer* ]]; then
    step "server behind PgBouncer"
    psql -h localhost -U postgres -qc "create role pgb_app login superuser password 'pgb_app_test'"
    psql -h localhost -U postgres -qc "create database lane_pgbouncer_test owner pgb_app"
    sudo apt-get install -y -qq --no-install-recommends pgbouncer >/dev/null
    sudo systemctl stop pgbouncer
    printf '%s\n' '[databases]' 'lane_pgbouncer_test = host=127.0.0.1 port=5432 dbname=lane_pgbouncer_test' '[pgbouncer]' \
      'listen_addr = 127.0.0.1' 'listen_port = 6432' 'auth_type = scram-sha-256' 'auth_file = /tmp/pgbouncer-users.txt' \
      'pool_mode = transaction' 'max_prepared_statements = 1000' 'default_pool_size = 20' 'logfile = /tmp/pgbouncer.log' \
      'pidfile = /tmp/pgbouncer.pid' > /tmp/pgbouncer.ini
    printf '"pgb_app" "%s"\n' "$(psql -h localhost -U postgres -Atc "select rolpassword from pg_authid where rolname='pgb_app'")" > /tmp/pgbouncer-users.txt
    pgbouncer -d /tmp/pgbouncer.ini; sleep 1
    PAPERBOAT_TEST_PGBOUNCER_DSN="postgres://pgb_app:pgb_app_test@127.0.0.1:6432/lane_pgbouncer_test?sslmode=disable" \
    PAPERBOAT_TEST_DATABASE_DSN="postgres://pgb_app:pgb_app_test@127.0.0.1:5432/lane_pgbouncer_test?sslmode=disable" \
      go test -json -race -count=1 -run '^TestServerRunsBehindTransactionPoolingPgBouncerOnPostgres$' ./internal/db |
      python3 ../tools/gotest-json.py --save "$events/pgbouncer.jsonl" --verbose || failed=1
    tail -20 /tmp/pgbouncer.log || true
  fi
  if [ -z "$RUN" ] || [[ $RUN == *Performance* ]]; then
    step "server performance budgets"
    psql -h localhost -U postgres -qc "create database lane_perf_test"
    PAPERBOAT_PERF_DATABASE_DSN="postgres://postgres:postgres@localhost:5432/lane_perf_test?sslmode=disable" \
      go test -json -count=1 -timeout 30m -run '^TestPerformanceBudgetsOnSeededPostgres$' ./internal/app |
      python3 ../tools/gotest-json.py --save "$events/perf.jsonl" --verbose || failed=1
  fi
  step "migration tests"
  tests=$(grep -l PAPERBOAT_MIGRATION_TEST_DATABASE_DSN internal/db/*_test.go | xargs grep -ho '^func Test[A-Za-z0-9_]*' | sed 's/^func //')
  [ -z "$RUN" ] || tests=$(grep -E -- "$RUN" <<<"$tests" || true)
  for t in $tests; do
    n=$((n + 1))
    psql -h localhost -U postgres -qc "create database lane_migration_${n}_test"
    PAPERBOAT_MIGRATION_TEST_DATABASE_DSN="postgres://postgres:postgres@localhost:5432/lane_migration_${n}_test?sslmode=disable&statement_timeout=600000" \
      go test -json -race -count=1 -run "^${t}\$" ./internal/db | python3 ../tools/gotest-json.py --save "$events/migrations.jsonl" || failed=1
  done
  return $failed
}

cli_extras() {
  local failed=0 run=() v=()
  [ -z "$RUN" ] || { run=(-run "$RUN"); v=(--verbose); }
  step "cli tests that need root"
  ../tools/cli-root-tests.sh -json "${run[@]}" | python3 ../tools/gotest-json.py --save "$events/root.jsonl" "${v[@]}" || failed=1
  [ -z "$RUN" ] || return $failed
  step "cli container installs and Windows executable branding"
  PB_CONTAINER_TESTS=1 PB_WINRES_BUILD_CHECK=1 go test -json -count=1 -timeout 30m -run '^TestInstallerInstallsOpenSSHInMinimalContainers$' ./tools |
    python3 ../tools/gotest-json.py --save "$events/container-install.jsonl" --verbose || failed=1
  PB_CONTAINER_TESTS=1 PB_WINRES_BUILD_CHECK=1 go test -json -count=1 -timeout 30m -run '^TestBuiltWindowsExecutableNamesPaperboat$' ./tools/mkwinres |
    python3 ../tools/gotest-json.py --save "$events/winres.jsonl" --verbose || failed=1
  return $failed
}

bun_module() { # console and admin
  local v; v=$(sed -n 's/.*"packageManager": "bun@\(.*\)".*/\1/p' "$module/package.json")
  curl -fsSL https://bun.sh/install | bash -s "bun-v$v" >/dev/null
  cd "$module"; bun install --frozen-lockfile; bun run check
}

e2e_core() {
  install_go
  docker run -d --name pg -p 5432:5432 -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=e2e_test postgres:17 >/dev/null
  echo "127.0.0.1 e2e-server.example.test" | sudo tee -a /etc/hosts >/dev/null
  sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80 >/dev/null
  until docker exec pg pg_isready -U postgres -q; do sleep 1; done
  cd server
  export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/e2e_test?sslmode=disable' PAPERBOAT_E2E_CORE=1
  python3 ../tools/testwrapper.py go test -count=1 -timeout 45m -v -run '^TestE2ECore$' ./internal/app | tee /tmp/core.log
  grep -q -- '^--- PASS: TestE2ECore ' /tmp/core.log
}

case $module in
  shared | cli | relay | edge | helper | server) go_module ;;
  console | admin) bun_module ;;
  smoke) export PATH=/usr/bin:$PATH # the system python3 (the image's pyenv one has no apt packages), as on GitHub
         sudo apt-get install -y -qq --no-install-recommends sshpass python3-pexpect >/dev/null # on GitHub's image, not CircleCI's
         python3 -m unittest discover -s tools/device-smoke -p 'test_*.py' -v
         python3 -m unittest discover -s tools/quick-update -p 'test_*.py' -v ;;
  e2e) e2e_core ;;
  release) tools/release-rehearsal.sh ;; # the whole release deploy, three runs (deploy/README.md "Release deploy")
  *) echo "circle-job: unknown module '$module'" >&2; exit 2 ;;
esac
