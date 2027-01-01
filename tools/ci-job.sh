#!/usr/bin/env bash
# The one place the CI checks are written down. .circleci/config.yml runs every Linux job through it and .github/workflows/test.yml runs
# the macOS and Windows jobs through it, so a step exists once. Nothing here is specific to a CI service except the Go install, which only
# CircleCI's bare machine needs.
#   tools/ci-job.sh <job>        env: RUN (go test -run pattern; narrows the run and skips the policy checks), COUNT (go test -count),
#                             PACKAGES (space-separated go packages; a shard of tools/ci-shard-circle.py, extras run only unsharded)
# Jobs:
#   shared cli relay edge helper server   one Go module: vet, policy and static analysis, go test -race, and the module's extra suites
#                                         (LINT_ONLY=1: only gofmt, vet, policy checks and extras, LINT_ONLY=checks or extras: one half; the shards run the tests)
#   console admin                         bun run check
#   visual                                RUN=<before>..<after>: every page of console and admin at both commits, and the pixels that differ
#                                         (tools/web-visual-diff.mjs; PACKAGES=<pattern of page names> narrows it); only when named
#   smoke                                 the device harness's Python unit tests
#   policy                                the repository's own checks (tools, deploy, probe, status, migration numbers, domains, doc links)
#   scim                                  the team directory against scim2-tester, a real authentik and Google's description
#   e2e | e2e-multi                       the end-to-end core / three server instances
#   dev                                   make dev and make start from the first start to the reset (tools/dev-check.sh); only when named
#   prepush                               build, vet and lint of a push's Go packages, and its generated files (tools/hooks/pre-push --check-tree; its plan is .pb-prepush-plan.json, added to the ci/ branch by circle-test.sh); only when named
#   release                               tools/release-rehearsal.sh (the whole release deploy on one machine; only when named)
#   skew                                  the previous release's pb/edge/relay/pbh, console, admin panel and server against this commit, client and schema skew
#                                         (tools/device-smoke/skew_run.sh on this machine); RUN names the release being tagged, so
#                                         the previous release is the newest other release tag; only when named
#   skip-audit                            tools/skip-audit.py over the events of every Go job (gotest-events/<job>/*.jsonl)
#   platform                              macOS or Windows: MODULE=shared|cli; SHARED_STEPS=false skips go build and go vet;
#                                         PACKAGES, RACE, NATIVE as in .github/workflows/test.yml
#   console, admin                        RUN=loading: only tools/web-loading.mjs, what pages show while they load (PACKAGES=<pattern of page
#                                         names> narrows it); RUN=loading-report: in every look, with pictures, and it never fails
#   macos-root                            macOS: the cli tests that need root, under sudo (tools/cli-root-tests.sh); RUN narrows it
# Shard jobs of .circleci/config.yml set SHARD/SHARDS (1-based shard and shard count): cli and server shards test
# their packages, e2e shards run their update-matrix cells. The same split tools/ci-shard-circle.py dispatches by
# hand, so the config and the dispatcher never drift apart.
# Every check of a job runs even after one fails; the exit status is 1 when any failed.
# On CircleCI the saved go test events also become JUnit XML in /tmp/ci-results (junit_results).
set -uo pipefail
cd "$(dirname "$0")/.." || exit 2
root=$PWD job=${1:-${MODULE:-}} RUN=${RUN:-} COUNT=${COUNT:-1} PACKAGES=${PACKAGES:-} SHARD=${SHARD:-} SHARDS=${SHARDS:-} LINT_ONLY=${LINT_ONLY:-}
[ -n "$job" ] || { sed -n '2,3p;5,14p' "$0" | sed 's/^# \{0,1\}//' >&2; exit 2; }
events=$root/gotest-events/${CIRCLE_JOB:-$job}; mkdir -p "$events" # one directory per job name, so shards never share one
# tools/testwrapper.py records a test that failed and passed on retry here; tools/flaky_issues.py turns each into an issue.
export PB_FLAKY_DIR=${RUNNER_TEMP:-$root}/flaky; mkdir -p "$PB_FLAKY_DIR"
export GOTEST_EVENTS=$events PATH=/usr/local/go/bin:$HOME/.bun/bin:$PATH
wrapper=$root/tools/testwrapper.py
failed=0
# step NAME: the heading of a step, with the free disk (the cli job filled its 100 GiB disk twice: no space left on device)
step() { printf '\n=== %s ===\n' "$*"; df -h / "$HOME" 2>/dev/null | awk 'NR>1 && !seen[$1]++ {printf "disk: %s free of %s (%s used) on %s\n", $4, $2, $5, $6}'; }
# check cmd...: a step that must not stop the others
red="" # what failed, named again in the last lines: CircleCI cuts the head off a long log
check() { "$@" || { red+="$*"$'\n'; failed=1; }; }
in_dir() { (cd "$1" && shift && "$@") || { red+="$*"$'\n'; failed=1; }; } # in_dir DIR cmd...: check, in another directory

install_go() { # exactly .go-version's Go on every runner: CircleCI's image ships another one (tools/go-ensure.sh)
  local gobin; gobin=$("$root/tools/go-ensure.sh") || exit 1
  export PATH=$gobin:$PATH GOTOOLCHAIN=local
  go version
}
apt_install() { sudo apt-get update -qq && sudo apt-get install -y -qq --no-install-recommends "$@" >/dev/null; }
install_pwsh() { # GitHub's runners ship PowerShell; this machine does not (the TestInstallPowerShell* and real-shell tests skip without it)
  command -v pwsh >/dev/null && return
  curl -fsSL -o /tmp/packages-microsoft-prod.deb "https://packages.microsoft.com/config/ubuntu/$(. /etc/os-release && echo "$VERSION_ID")/packages-microsoft-prod.deb" &&
    sudo dpkg -i /tmp/packages-microsoft-prod.deb >/dev/null && apt_install powershell || echo "WARNING: PowerShell was not installed; its tests will skip and the skip audit fails"
}
install_node() { # the official Node.js release for the dev server tests (splitdns TestGatewayRealDevServer*), user-scoped under /tmp
  command -v node >/dev/null && return
  local v=22.11.0
  curl -fsSL "https://nodejs.org/dist/v$v/node-v$v-linux-x64.tar.xz" | tar -xJ -C /tmp && export PATH=/tmp/node-v$v-linux-x64/bin:$PATH
}
start_postgres() { # NAME PORT DB [postgres args...]: an empty PostgreSQL in a container, ready
  local name=$1 port=$2 db=$3; shift 3
  docker run -d --name "$name" -p "$port:5432" -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB="$db" postgres:17 "$@" >/dev/null
  for _ in $(seq 60); do docker exec "$name" pg_isready -U postgres -d "$db" -q 2>/dev/null && return 0; sleep 1; done
  docker logs "$name"; return 1
}
start_pocket_id() { # a real sign-in provider for TestPocketID, with a certificate of its own; needs start_postgres's docker
  local dir=/tmp/pocket-id key; key=$(openssl rand -hex 16)
  mkdir -p $dir/data && chmod 777 $dir/data
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -subj /CN=localhost -addext subjectAltName=DNS:localhost -keyout $dir/key.pem -out $dir/cert.pem 2>/dev/null
  chmod 644 $dir/key.pem
  docker run -d --name pocket-id --add-host host.docker.internal:host-gateway -p 127.0.0.1:1411:1411 -v $dir:/tls:ro -v $dir/data:/app/data -e APP_URL=https://localhost:1411 \
    -e ENCRYPTION_KEY="$(openssl rand -hex 32)" -e STATIC_API_KEY="$key" -e DISABLE_RATE_LIMITING=true -e TLS_CERT_FILE=/tls/cert.pem -e TLS_KEY_FILE=/tls/key.pem \
    -e ANALYTICS_DISABLED=true -e VERSION_CHECK_DISABLED=true \
    pocketid/pocket-id:v3.6.0@sha256:ac9641f9d6edf9f98f02aa946706206fea63ffe18e8d7c05fe142c8f03b9de21 >/dev/null
  export PAPERBOAT_TEST_POCKET_ID_URL=https://localhost:1411 PAPERBOAT_TEST_POCKET_ID_CA=$dir/cert.pem PAPERBOAT_TEST_POCKET_ID_KEY=$key
  for _ in $(seq 60); do curl -fsS --cacert $dir/cert.pem https://localhost:1411/healthz >/dev/null 2>&1 && return 0; sleep 1; done
  docker logs pocket-id; return 1
}
company_providers() { # the providers a team signs in at in server/ee/teamidentity's tests, which start them: Dex, and Vercel's emulator on Node
  export PAPERBOAT_TEST_DEX_IMAGE=dexidp/dex:v2.46.1@sha256:65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab
  export PAPERBOAT_TEST_NODE_IMAGE=node:24-alpine@sha256:deb5d6677935319519001805859a80efb24b45a7e9e291f574809f3b938eba6f PAPERBOAT_TEST_EMULATE_DIR=/tmp/emulate
  mkdir -p "$PAPERBOAT_TEST_EMULATE_DIR"
  docker pull -q "$PAPERBOAT_TEST_DEX_IMAGE" & local dex=$!
  docker run --rm --user "$(id -u)" -e HOME=/tmp -v "$PAPERBOAT_TEST_EMULATE_DIR:/app" -w /app "$PAPERBOAT_TEST_NODE_IMAGE" \
    npm install --ignore-scripts --no-audit --no-fund --before=2026-12-30 emulate@0.15.0
  [ $? = 0 ] && wait $dex
}
# start_garage: the S3 service a self-hosted server runs, one node with one bucket and key, on 127.0.0.1:3900
start_garage() {
  local dir; dir=$(mktemp -d)
  export PAPERBOAT_TEST_GARAGE_ADDRESS=127.0.0.1:3900 PAPERBOAT_TEST_GARAGE_BUCKET=paperboat-test
  PAPERBOAT_TEST_GARAGE_ACCESS_KEY=GK$(openssl rand -hex 16); PAPERBOAT_TEST_GARAGE_SECRET_KEY=$(openssl rand -hex 32)
  export PAPERBOAT_TEST_GARAGE_ACCESS_KEY PAPERBOAT_TEST_GARAGE_SECRET_KEY
  printf '%s\n' 'metadata_dir = "/var/lib/garage/meta"' 'data_dir = "/var/lib/garage/data"' 'db_engine = "sqlite"' 'replication_factor = 1' \
    'rpc_bind_addr = "[::]:3901"' "rpc_secret = \"$(openssl rand -hex 32)\"" '[s3_api]' 's3_region = "garage"' 'api_bind_addr = "[::]:3900"' >"$dir/garage.toml"
  docker run -d --name garage -p 127.0.0.1:3900:3900 -v "$dir/garage.toml:/etc/garage.toml:ro" \
    -e GARAGE_DEFAULT_ACCESS_KEY="$PAPERBOAT_TEST_GARAGE_ACCESS_KEY" -e GARAGE_DEFAULT_SECRET_KEY="$PAPERBOAT_TEST_GARAGE_SECRET_KEY" \
    -e GARAGE_DEFAULT_BUCKET="$PAPERBOAT_TEST_GARAGE_BUCKET" \
    dxflrs/garage:v2.6.0@sha256:4b5a318fc9fe2fbec5d3af590eeafe05d83492e6411266fa0b9e215c20264013 /garage server --single-node --default-bucket >/dev/null || return 1
  for _ in $(seq 60); do docker exec garage /garage bucket info "$PAPERBOAT_TEST_GARAGE_BUCKET" >/dev/null 2>&1 && return 0; sleep 1; done
  docker logs garage; return 1
}
# run_go FILE [--verbose] [go test args...]: go test through the flaky-test wrapper, its events saved for the skip audit. --verbose (and
# any narrowed run) prints every test, so a run's log shows each test that ran (--- PASS).
run_go() {
  local file=$1 verbose=(); shift
  [ "${1:-}" != --verbose ] || { verbose=(--verbose); shift; }
  python3 "$wrapper" --save "$events/$file.jsonl" ${RUN:+--verbose} "${verbose[@]}" go test "$@"
}

go_module() {
  local module=$job run=() pg=false
  [ "$module" = server ] || [ "$module" = edge ] && pg=true
  [ -z "$RUN" ] || run=(-run "$RUN")
  shard_plan # SHARD/SHARDS (a shard job) set PACKAGES (cli, server) or RUN (e2e) from the sharded plan
  install_go
  if $pg; then
    # Packages test side by side here, some with 100,000 rows in one transaction: with the default lock space the others fail
    # with "out of shared memory".
    start_postgres pg 5432 lane_test -c max_locks_per_transaction=512 -c max_pred_locks_per_transaction=2048 || failed=1
    apt_install postgresql-client
    export PGPASSWORD=postgres
    export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/lane_test?sslmode=disable&statement_timeout=600000'
  fi
  if [ "$module" = cli ]; then
    apt_install zsh libnss3-tools # TestPasteAndDropIntoShells/zsh and the NSS trust tests (certutil) must run, not skip
    install_pwsh
  fi
  cd "$root/$module" || exit 2
  if [ "$module" = server ] && [ -z "${LINT_ONLY:-}" ] && { [ -z "$PACKAGES" ] || [[ $PACKAGES == *internal/signin* ]]; }; then
    start_pocket_id || failed=1
  fi
  if [ "$module" = server ] && [ -z "${LINT_ONLY:-}" ] && { [ -z "$PACKAGES" ] || [[ $PACKAGES == *ee/teamidentity* ]]; }; then
    company_providers || failed=1
  fi
  if [ "$module" = server ]; then # the packaged-helper enrollment tests run a real pbh
    (cd ../helper && CGO_ENABLED=0 go build -o /tmp/pbh ./cmd/pbh) || failed=1; export PBH_TEST_BINARY=/tmp/pbh
  fi
  if [ -n "${LINT_ONLY:-}" ]; then
    [ "$LINT_ONLY" = extras ] || lint_steps
    [ "$LINT_ONLY" = checks ] || module_extras
    clean_tree; return
  fi
  if [ "$module" = helper ] && ! in_shard 1; then module_extras; clean_tree; return; fi
  if [ -z "$PACKAGES" ]; then lint_steps; fi
  step "go test -race"
  if [ -n "$PACKAGES" ]; then
    # A package shard: only these packages; vet, policy and extras run in the lint job or not at all.
    # A list given by hand may name packages this module excludes by build constraints, which go test
    # refuses as "setup failed": keep the packages that have tests here (as platform_job does).
    pkgs=$(go list -e -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $PACKAGES)
    if [ -z "$pkgs" ]; then echo "no test packages in this shard"; return 0; fi
    check run_go main -race -count="$COUNT" -timeout 30m -exec "$root/tools/pg-test-exec.sh" "${run[@]}" $pkgs
    clean_tree
    return
  fi
  check run_go main -race -count="$COUNT" -timeout 30m -exec "$root/tools/pg-test-exec.sh" "${run[@]}" ./...
  module_extras
  clean_tree
}

# lint_steps: shared imports, gofmt, vet and policy checks for one module (no tests).
lint_steps() {
  [ "$module" != shared ] || check ../tools/check-shared-imports.sh
  step "gofmt"; unformatted=$(gofmt -l .); [ -z "$unformatted" ] || { echo "gofmt: $unformatted"; failed=1; }
  step "go vet"; check go vet ./...
  if [ -z "$RUN" ]; then
    if [ "$module" = server ]; then
      step "server policy checks, static analysis, reproducible build, binary size, vulnerabilities, licenses"
      apt_install python3-yaml python3-cryptography ripgrep
      check /usr/bin/python3 -m unittest discover -s ../.github/tests -p 'test_*.py'
      check make -k policy-checks static-analysis reproducible-builds binary-size-check vulnerability-check license-check
      step "server core without server/ee"; check /usr/bin/python3 ../tools/check_server_core.py
    else
      step "source policy and static analysis"
      apt_install ripgrep
      check ../tools/verify-source-policy.sh "$module"; check ../tools/verify-static-analysis.sh "$module"
      [ "$module" != cli ] || check ./tools/verify-peer-dependencies.sh # the pinned peer modules and import rules (make -C cli dependencies)
    fi
  fi
}

# module_extras: the module's extra suites.
module_extras() {
  case $module in
    server) server_extras ;; cli) cli_extras ;; edge) edge_extras ;; helper) helper_extras ;;
  esac
}

# clean_tree: a test that changes a tracked file or leaves an untracked one fails here.
clean_tree() {
  step "tests left the tree clean"
  local status; status=$(git -C "$root" status --porcelain); [ -z "$status" ] || { echo "tests changed tracked files or left untracked files behind:"; echo "$status"; failed=1; }
}

# shard_plan: SHARD/SHARDS (a shard job of the test workflow) set PACKAGES (cli, server) or RUN (e2e)
# from the sharded plan, the same split tools/ci-shard-circle.py dispatches by hand.
shard_plan() {
  [ -n "$SHARD" ] && [ "$job" != helper ] || return 0 # helper's shards: helper_extras
  local split; split=$(python3 "$root/tools/ci-shard-circle.py" --job "$job" --shards "${SHARDS:?SHARDS is required with SHARD}" --shard "$SHARD" --print) || exit 2
  case $job in
    cli | server) PACKAGES=$split ;;
    e2e) RUN=$split ;;
    *) echo "ci-job: no sharded plan for job '$job'" >&2; exit 2 ;;
  esac
}

# wants PATTERN: the extra suite runs in a full run, or in a narrowed one whose -run names it
wants() { [ -z "$RUN" ] || [[ $RUN == *$1* ]]; }

server_extras() {
  local t n=0 tests
  if wants PgBouncer; then
    step "server behind PgBouncer (transaction pooling)" # its own role: the test stores role defaults (ALTER ROLE ... SET)
    psql -h localhost -U postgres -qc "create role pgb_app login superuser password 'pgb_app_test'"
    psql -h localhost -U postgres -qc "create database lane_pgbouncer_test owner pgb_app"
    apt_install pgbouncer
    sudo systemctl stop pgbouncer # the package starts its own service on 6432
    printf '%s\n' '[databases]' 'lane_pgbouncer_test = host=127.0.0.1 port=5432 dbname=lane_pgbouncer_test' '[pgbouncer]' \
      'listen_addr = 127.0.0.1' 'listen_port = 6432' 'auth_type = scram-sha-256' 'auth_file = /tmp/pgbouncer-users.txt' \
      'pool_mode = transaction' 'max_prepared_statements = 1000' 'default_pool_size = 20' 'logfile = /tmp/pgbouncer.log' \
      'pidfile = /tmp/pgbouncer.pid' > /tmp/pgbouncer.ini
    printf '"pgb_app" "%s"\n' "$(psql -h localhost -U postgres -Atc "select rolpassword from pg_authid where rolname='pgb_app'")" > /tmp/pgbouncer-users.txt
    pgbouncer -d /tmp/pgbouncer.ini; sleep 1
    PAPERBOAT_TEST_PGBOUNCER_DSN="postgres://pgb_app:pgb_app_test@127.0.0.1:6432/lane_pgbouncer_test?sslmode=disable" \
    PAPERBOAT_TEST_DATABASE_DSN="postgres://pgb_app:pgb_app_test@127.0.0.1:5432/lane_pgbouncer_test?sslmode=disable" \
      check run_go pgbouncer --verbose -race -count=1 -run '^TestServerRunsBehindTransactionPoolingPgBouncerOnPostgres$' ./internal/db
    tail -20 /tmp/pgbouncer.log || true
  fi
  if wants Garage; then
    step "storage links against a real Garage"
    start_garage || failed=1
    check run_go garage --verbose -race -count=1 -timeout 10m -run '^TestGarage' ./internal/teambucket
    # A skip exits 0: the tests must have passed here.
    for t in TestGarageSignedUploads TestGarageClearsRemovedWorkspaces TestGarageKeepsForeignCORSRules; do
      grep -q "\"Action\":\"pass\".*\"Test\":\"$t\"" "$events/garage.jsonl" || { echo "the Garage test $t skipped or did not run"; failed=1; }
    done
  fi
  if wants Performance || wants AHundredMachines; then
    # Latency budgets run serially: no -race and no other package on the PostgreSQL, so a median measures the code, not the neighbours.
    step "server performance budgets (seeded PostgreSQL) and the 100-machine inventory"
    if wants Performance; then
      check psql -h localhost -U postgres -qc "drop database if exists lane_perf_test with (force)" -c "create database lane_perf_test"
      PAPERBOAT_PERF_DATABASE_DSN="postgres://postgres:postgres@localhost:5432/lane_perf_test?sslmode=disable" \
        check run_go perf --verbose -count=1 -timeout 30m -run '^TestPerformanceBudgetsOnSeededPostgres$' ./ee/e2e
    fi
    if wants AHundredMachines; then
      check psql -h localhost -U postgres -qc "drop database if exists lane_inventory_perf_test with (force)" -c "create database lane_inventory_perf_test"
      PAPERBOAT_PERF_TESTS=1 PAPERBOAT_TEST_DATABASE_DSN="postgres://postgres:postgres@localhost:5432/lane_inventory_perf_test?sslmode=disable&statement_timeout=600000" \
        check run_go inventory-perf --verbose -count="$COUNT" -timeout 30m -run '^TestMachineInventoryListsAHundredMachinesWithoutPerRowQueriesOnPostgres$' ./internal/usermachines
    fi
  fi
  if wants PredicateLockPool; then
    step "usermachines on a tiny predicate-lock pool" # restart-only setting: its own PostgreSQL with the pool the tests' skip message names
    start_postgres predpool 5433 lane_predpool_test -c max_pred_locks_per_transaction=10 -c max_connections=60 -c max_wal_senders=0 \
      -c wal_level=minimal -c max_worker_processes=2 -c autovacuum_max_workers=2 || failed=1
    PAPERBOAT_TEST_DATABASE_DSN="postgres://postgres:postgres@localhost:5433/lane_predpool_test?sslmode=disable&statement_timeout=600000" \
      check run_go predpool --verbose -race -count="$COUNT" -timeout 15m -run 'PredicateLockPoolIsSmallOnPostgres$' ./internal/usermachines
    # A skip exits 0, and the skip audit allows this one: the tests must have passed here.
    for t in TestRevokeCompletesWhenThePredicateLockPoolIsSmallOnPostgres TestFinalDeleteOfAMachineWithManySessionsCompletesWhenThePredicateLockPoolIsSmallOnPostgres; do
      [ -n "$RUN" ] || grep -q "\"Action\":\"pass\".*\"Test\":\"$t\"" "$events/predpool.jsonl" || { echo "the tiny-pool test $t skipped or did not run"; failed=1; }
    done
  fi
  step "migration tests (each on its own empty database, as an ordinary user: a migration that needs a superuser fails)"
  psql -h localhost -U postgres -qc "create role ordinary login password 'ordinary_test'"
  tests=$(grep -l PAPERBOAT_MIGRATION_TEST_DATABASE_DSN internal/db/*_test.go | xargs grep -ho '^func Test[A-Za-z0-9_]*' | sed 's/^func //')
  [ -z "$RUN" ] || tests=$(grep -E -- "$RUN" <<<"$tests" || true)
  for t in $tests; do
    n=$((n + 1))
    psql -h localhost -U postgres -qc "create database lane_migration_${n}_test owner ordinary"
    PAPERBOAT_MIGRATION_TEST_DATABASE_DSN="postgres://ordinary:ordinary_test@localhost:5432/lane_migration_${n}_test?sslmode=disable&statement_timeout=600000" \
      check python3 "$wrapper" --save "$events/migrations.jsonl" go test -race -count=1 -run "^${t}\$" ./internal/db
  done
}

cli_extras() {
  local run=(); [ -z "$RUN" ] || run=(-run "$RUN" -v)
  step "cli tests that need root (under sudo)"
  PB_TESTWRAPPER_SAVE="$events/root.jsonl" check ../tools/cli-root-tests.sh "${run[@]}"
  if wants DevServer; then
    step "gateway in front of real dev servers (Vite 6, webpack-dev-server 5: page, hot-reload websocket, edit)"
    install_node
    PB_DEVSERVER_TEST=1 run_go devserver --verbose -count=1 -timeout 15m -run '^TestGatewayRealDevServer' ./internal/splitdns | tee /tmp/devserver.log
    [ "${PIPESTATUS[0]}" = 0 ] || failed=1
    # A skipped test passes silently: both must show their PASS line.
    grep -q -- '--- PASS: TestGatewayRealDevServerVite' /tmp/devserver.log && grep -q -- '--- PASS: TestGatewayRealDevServerWebpack' /tmp/devserver.log ||
      { echo "a real dev server test did not pass"; failed=1; }
    step "forged Paperboat-User-* headers against real Python and Node.js servers"
    python3 -m venv /tmp/realservers || { apt_install python3-venv; check python3 -m venv /tmp/realservers; }
    check /tmp/realservers/bin/pip install -q gunicorn==23.0.0 waitress==3.0.2
    PATH=/tmp/realservers/bin:$PATH run_go realservers --verbose -count=1 -timeout 5m -run '^TestReal' ./internal/hostruntime/appidentity | tee /tmp/realservers.log
    [ "${PIPESTATUS[0]}" = 0 ] || failed=1
    for t in PythonServersGetNoForgedNames/gunicorn PythonServersGetNoForgedNames/waitress Python Node Go; do # a skip passes silently
      grep -q -- "--- PASS: TestReal$t" /tmp/realservers.log || { echo "the real $t server test did not pass"; failed=1; }
    done
  fi
  if wants OpenBrowser; then
    step "an open Chrome through pb exit use and off (real desktop setting, as root in a session of its own)"
    check curl -fsSLo /tmp/chrome.deb https://dl.google.com/linux/direct/google-chrome-stable_current_amd64.deb
    check apt_install /tmp/chrome.deb dbus dconf-gsettings-backend gsettings-desktop-schemas libglib2.0-bin
    check run_go open-browser --verbose -count=1 -timeout 5m -run '^TestOpenBrowserThroughExitUseAndOff$' -exec \
      "sudo env HOME=/root CI=true GITHUB_ACTIONS=true XDG_CURRENT_DESKTOP=GNOME dbus-run-session --" ./internal/privatetunnelproxy
    grep -q '"Action":"pass".*"Test":"TestOpenBrowserThroughExitUseAndOff"' "$events/open-browser.jsonl" || { echo "the open browser test skipped or did not run"; failed=1; }
  fi
  [ -z "$RUN" ] || return 0
  # Make room first: the container installs pull images and cross-compile cmd/pb twice, on a disk the -race builds, the root run's
  # second build cache and the restored Go cache already filled.
  docker system prune -af >/dev/null 2>&1 || true
  go clean -testcache
  rm -rf /tmp/go-build* /tmp/pb-root-gocache /tmp/pb-root-gopath 2>/dev/null || true
  step "cli container installs and Windows executable branding" # pulls images and installs OpenSSH in them; cross-compiles cmd/pb twice
  PB_CONTAINER_TESTS=1 PB_WINRES_BUILD_CHECK=1 check run_go container-install --verbose -count=1 -timeout 30m -run '^TestInstallerInstallsOpenSSHInMinimalContainers$' ./tools
  PB_CONTAINER_TESTS=1 PB_WINRES_BUILD_CHECK=1 check run_go winres --verbose -count=1 -timeout 30m -run '^TestBuiltWindowsExecutableNamesPaperboat$' ./tools/mkwinres
}

edge_extras() {
  wants Drain || wants PBJoins || return 0
  step "browser terminal drain across updates (edge + machine)" # the machine side is a compiled test binary built in cli
  (cd ../cli && go test -c -o /tmp/drain-machine.test ./internal/browserterminal) || { failed=1; return; }
  PAPERBOAT_DRAIN_MACHINE_TEST_BINARY=/tmp/drain-machine.test \
    run_go drain --verbose -race -count=1 -timeout 10m -run '^(TestBrowserTerminalDrainAcrossUpdates|TestPBJoinsASharedTerminalThroughTheEdge)$' ./internal/runtime | tee /tmp/drain.log
  [ "${PIPESTATUS[0]}" = 0 ] || failed=1
  # A skipped test passes silently: both sides must show their PASS line.
  grep -q -- '--- PASS: TestBrowserTerminalDrainAcrossUpdates' /tmp/drain.log && grep -q -- '--- PASS: TestBrowserTerminalDrainMachine' /tmp/drain.log &&
    grep -q -- '--- PASS: TestPBJoinsASharedTerminalThroughTheEdge' /tmp/drain.log ||
    { echo "the browser terminal drain check did not pass on both sides"; failed=1; }
}

# The helper's shards (SHARD=1..5) are the real installs, each on a machine of its own; the first has the Go tests too.
helper_extras() {
  local parts=()
  if in_shard 1; then parts+=(lifecycle); fi
  if in_shard 2; then parts+=(reports); fi
  if in_shard 3; then parts+=(flood); fi
  if in_shard 4; then parts+=(moves); fi
  if wants OneMachine && [ ${#parts[@]} -gt 0 ]; then
    step "one machine set up by pbh apply: ${parts[*]}"; check "$root/helper/deploy/test-one-machine.sh" "${parts[@]}"
  fi
  if wants TwoMachines && in_shard 5; then step "parts alone on a second machine"; check "$root/helper/deploy/test-two-machines.sh"; fi
  wants DockerEdge && in_shard 1 || return 0
  step "docker edge handover (local fixture image)"
  docker pull alpine:3.21 >/dev/null
  PAPERBOAT_TEST_DOCKER_BASE_IMAGE=alpine:3.21 check run_go docker-handover --verbose -race -count=1 -timeout 10m \
    -run '^(TestDockerEdgeInstallHandsOverWithoutStoppingTheServingContainer|TestDockerEdgeOnlyUpgradeAdoptsRelayAndHandsOverEdge)$' ./internal/containers
}

install_bun() { # DIR: the bun its package.json names, on CircleCI's bare machine
  local v; v=$(sed -n 's/.*"packageManager": "bun@\(.*\)".*/\1/p' "$1/package.json")
  [ -z "${CIRCLECI:-}" ] || curl -fsSL https://bun.sh/install | bash -s "bun-v$v" >/dev/null
}

bun_module() { # console and admin
  install_bun "$job"; [ -z "${CIRCLECI:-}" ] || install_go # the console's WASM builds need Go
  step "bun install" && check bun install --frozen-lockfile
  if [[ $RUN == loading* ]]; then # -run loading: only what pages look like while they load, or loading-report: all looks, with pictures
    step "build $job" && (cd "$job" && bun run build) >/tmp/ci-output/build.log 2>&1 || { tail -n 60 /tmp/ci-output/build.log; failed=1; return 0; }
    install_chromium; loading_check; return 0
  fi
  # The console's shards (SHARD=1..4): 1 the check, 2 to 4 the scripted browser checks, each a quarter of what pages show while they load.
  if in_shard 1; then
    step "check of $job and the shared parts (packages/ui)" && check bun run check --continue=always --filter="./$job"
    step "formatted (prettier)"; in_dir "$job" bun run format:check; in_dir packages/ui bun run format:check
  fi
  [ -n "${CIRCLECI:-}" ] || return 0 # the browser step: the machine image has none
  # The check builds last: after a failed test the browser checks still get their build, so that one run shows everything.
  if [ ! -f "$job/.next/BUILD_ID" ]; then in_dir "$job" bun run build; fi
  step "$job in a browser" && install_chromium
  loading_check # SHARD and SHARDS are its own too
  mkdir -p /tmp/ci-output/shots
  if [ "$job" = admin ]; then SHOTS=/tmp/ci-output/shots in_dir admin node scripts/check-admin.mjs; SHOTS=/tmp/ci-output/shots/passkeys in_dir admin timeout 600 node scripts/check-passkeys.mjs; elif [ "$SHARD" != 1 ]; then console_browser; fi
}

in_shard() { [ -z "$SHARD" ] || [ "$SHARD" = "$1" ]; }

loading_check() { # what the built console or admin shows while it loads, against the loaded page (tools/web-loading.mjs)
  step "$job while it loads"
  local all=(); [ "$RUN" != loading-report ] || all=(REPORT=1 PICTURES=1 LOOKS=light-1280,dark-1280,light-360,dark-360)
  check env ONLY="$PACKAGES" "${all[@]}" node tools/web-loading.mjs "$job" /tmp/ci-output/loading
  tar -czf /tmp/ci-output/loading.tgz -C /tmp/ci-output loading; rm -rf /tmp/ci-output/loading/pictures
}

install_chromium() { # what the scripted browser checks read: PW_MODULE and PW_CHROMIUM
  check npm install --prefix /tmp/pw playwright-core@1.65.1
  node /tmp/pw/node_modules/playwright-core/cli.js install --with-deps chromium >/tmp/pw-install.log 2>&1 || tail -n 20 /tmp/pw-install.log
  export PW_MODULE=/tmp/pw/node_modules/playwright-core/index.mjs
  PW_CHROMIUM=$(node -e 'import(process.env.PW_MODULE).then((m) => console.log(m.chromium.executablePath()))') || failed=1; export PW_CHROMIUM
}

console_browser() { # against stub servers, no real one
  in_dir console bun run terminal:wasm; in_dir console bun run vault:wasm
  if in_shard 2; then console_own_servers; fi
  if [ "$SHARD" = 2 ]; then return 0; fi
  console_one_server
}

console_own_servers() { # checks that start a stub server and a console of their own
  mkdir -p /tmp/ci-output/shots; SHOTS=/tmp/ci-output/shots in_dir console node scripts/run-network-checks.mjs
  in_dir console timeout 600 node scripts/check-regions.mjs # its own stub and console
  in_dir console timeout 600 node scripts/check-private-domain.mjs # likewise
  mkdir -p /tmp/ci-output/shots/dns /tmp/ci-output/shots/dns-badges
  SHOTS=/tmp/ci-output/shots/dns in_dir console timeout 600 node scripts/check-dns-status.mjs # likewise
  SHOTS=/tmp/ci-output/shots/dns-badges in_dir console timeout 600 node scripts/check-dns-binding-badges.mjs # likewise
  SHOTS=/tmp/ci-output/shots in_dir console timeout 600 node scripts/check-shared-page.mjs # the page is made by cli's Go code
}

console_one_server() { # checks against one stub server and one console
  (cd console && exec node scripts/pages-stub.mjs) >/tmp/ci-output/pages-stub.log 2>&1 &
  (cd console && PAPERBOAT_SERVER_URL=http://127.0.0.1:4171 \
    WORKOS_REDIRECT_URI=http://127.0.0.1:3171/auth/callback exec bunx next dev -p 3171) >/tmp/ci-output/console-dev.log 2>&1 &
  for _ in $(seq 60); do curl -s -o /dev/null --max-time 60 http://127.0.0.1:3171 && break; sleep 1; done
  if in_shard 3; then console_checks_a; fi
  if in_shard 4; then console_checks_b; fi
}

console_checks_a() {
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 600 node scripts/check-selfhost-words.mjs
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 300 node scripts/check-arrivals.mjs
  ORIGIN=http://127.0.0.1:3171 SHOTS=/tmp/ci-output/shots/company in_dir console timeout 900 node scripts/check-company-sign-in.mjs
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 300 node scripts/check-ended-tunnels.mjs
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 600 node scripts/check-folder-drop.mjs
  ORIGIN=http://127.0.0.1:3171 SHOTS=/tmp/ci-output/shots in_dir console timeout 600 node scripts/check-inbox-folders.mjs
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 900 node scripts/check-inspector.mjs /tmp/ci-output/shots/inspector
}

console_checks_b() {
  local terminal
  for terminal in size panes tabs details; do # against the same stub and console
    OUT=/tmp/ci-output/shots/terminal ORIGIN=http://127.0.0.1:3171 in_dir console timeout 600 node "scripts/check-terminal-$terminal.mjs"
  done
  ORIGIN=http://127.0.0.1:3171 SHOTS=/tmp/ci-output/shots/one-line in_dir console timeout 900 node scripts/check-one-line.mjs
  ORIGIN=http://localhost:3171 SHOTS=/tmp/ci-output/shots/passkeys in_dir console timeout 900 node scripts/check-vault-passkeys.mjs # a name: no passkey belongs to an address
  ORIGIN=http://localhost:3171 SHOTS=/tmp/ci-output/shots/sign-in-passkeys in_dir console timeout 600 node scripts/check-sign-in-passkeys.mjs
  ORIGIN=http://127.0.0.1:3171 SHOTS=/tmp/ci-output/shots/invite-seats in_dir console timeout 600 node scripts/check-invite-seats.mjs
  ORIGIN=http://127.0.0.1:3171 SHOTS=/tmp/ci-output/shots/narrow in_dir console timeout 900 node scripts/check-narrow.mjs
  ORIGIN=http://127.0.0.1:3171 OUT=/tmp/ci-output/shots/dots in_dir console timeout 900 node scripts/check-status-dots.mjs
  ORIGIN=http://127.0.0.1:3171 in_dir console timeout 600 node scripts/check-machine-header.mjs
}

visual_job() { # RUN=<before>..<after>: console and admin of two commits photographed against the same stubs (tools/web-visual-diff.mjs)
  local before=${RUN%%..*} after=${RUN##*..} side app dir=/tmp/visual pids=() pid
  { [ -n "$RUN" ] && [ "$before" != "$RUN" ]; } || { echo "visual: name the commits: -run <before>..<after>" >&2; return 2; }
  install_bun console; [ -z "${CIRCLECI:-}" ] || install_go # the console's WASM builds need Go
  step "chromium" && install_chromium && check npm install --prefix /tmp/pw pngjs@7.0.0
  check bun install --frozen-lockfile # the page lists and stubs are this commit's
  for side in before after; do
    step "build $side (${!side})"
    git worktree add --detach "$dir/$side" "${!side:-HEAD}" || { failed=1; return; }
    (cd "$dir/$side" && bun install --frozen-lockfile) || { failed=1; return; }
    for app in console admin; do (cd "$dir/$side/$app" && bun run build) >"/tmp/ci-output/build-$side-$app.log" 2>&1 & pids+=($!); done
    for pid in "${pids[@]}"; do wait "$pid" || { tail -n 40 /tmp/ci-output/build-"$side"-*.log; failed=1; return; }; done; pids=()
  done
  step "pictures"; PNG_MODULE=/tmp/pw/node_modules/pngjs/lib/png.js ONLY=$PACKAGES check node tools/web-visual-diff.mjs "$dir/before" "$dir/after" /tmp/ci-output/visual
}

smoke_job() {
  export PATH=/usr/bin:$PATH # the system python3 (the image's pyenv one has no apt packages)
  apt_install sshpass python3-pexpect
  check python3 -m unittest discover -s tools/device-smoke -p 'test_*.py' -v -b
}

status_tests() { # the status Worker's own tests and type check (status/lib/decide.ts holds the rules); a workspace of the root bun.lock
  install_bun status
  step "status: bun install, test, check"; check bun install --frozen-lockfile; in_dir status bun run test; in_dir status bun run check; in_dir status bun run format:check
  [ -n "${CIRCLECI:-}" ] || return 0 # the browser step: the machine image has none
  step "status: the problems page in a browser"
  install_chromium
  in_dir status node dev/check-problems.mjs /tmp/ci-output/shots
  step "status: build"; in_dir status bun run build
  step "status: the page in a browser"; in_dir status timeout 600 node dev/check-page.mjs /tmp/ci-output/shots/status-page
}

marketing_tests() { # after status_tests, whose bun and `bun install` it uses
  step "marketing: formatted and type-checked"
  in_dir marketing bun run format:check
  PAPERBOAT_SITE_URL=https://www.example.test in_dir marketing bun run check # the config refuses to load without an address
  [ -n "${CIRCLECI:-}" ] || return 0 # the build reads marketing/.env, which may be someone's own elsewhere
  step "marketing: build, and check:site with this commit's pb"
  node marketing/checks/stub-server.mjs & local stub=$!
  printf '%s\n' PAPERBOAT_API_URL=http://127.0.0.1:18080 PAPERBOAT_SITE_URL=https://www.example.test \
    PAPERBOAT_SOURCE_URL=http://127.0.0.1:18080/paperboat PAPERBOAT_DOCS_URL=https://docs.example.test >marketing/.env
  in_dir cli go build -o /tmp/site-pb ./cmd/pb
  in_dir marketing bun run check:status; in_dir marketing bun run build; PB_BIN=/tmp/site-pb in_dir marketing bun run check:site
  kill "$stub"
}

policy_job() {
  export PATH=/usr/bin:$PATH
  install_go; apt_install python3-yaml python3-cryptography ripgrep
  check tools/verify-go-version.sh # .go-version, every go.mod and Dockerfile, and this runner's go agree
  check tools/go-ensure.sh --check
  check python3 -m unittest discover -s tools -p test_pr_checks.py
  check python3 -m unittest discover -s tools -p test_push.py
  check python3 -m unittest discover -s tools -p test_ci_gate.py
  check python3 -m unittest discover -s tools -p test_ci_second_account.py
  check python3 -m unittest discover -s tools -p test_ci_changes.py
  check python3 -m unittest discover -s tools -p test_ci_reuse.py # the job groups' inputs against go.mod, the paths the modules read and continue.yml's jobs
  check python3 -m unittest discover -s tools -p test_ci_shards.py # the e2e cell weights against the Go test's matrix
  check python3 -m unittest discover -s tools -p test_flaky_issues.py
  check python3 -m unittest discover -s tools -p test_status_alive.py
  check python3 -m unittest discover -s tools -p test_api_compat.py
  check python3 -m unittest e2e.selftests.test_group e2e.selftests.test_plan e2e.selftests.test_packed e2e.selftests.test_lease e2e.selftests.test_on_demand e2e.selftests.test_poolwatch e2e.selftests.test_core e2e.selftests.test_g19_sweep e2e.selftests.test_g30_console_pages e2e.selftests.test_hostbudget # the golden harness's group-lease tests and the sweep's tables against the console (25 s; the whole e2e/selftests discover is 743 s)
  check python3 -m unittest discover -s tools -p test_testwrapper.py # builds a tiny fake module with the runner's Go
  check python3 tools/check_domains.py; in_dir tools python3 -m unittest test_check_domains
  check python3 tools/check_doc_links.py; in_dir tools python3 -m unittest test_check_doc_links
  check python3 tools/error-words.py --check # the word lists against every module's error strings (it was a shared test: shared's group does not read the other modules)
  in_dir tools python3 -m unittest test_check_server_deployed test_check_fleet_deployed
  in_dir tools python3 -m unittest test_console_sourcemaps
  check python3 -m unittest discover -s deploy -p 'test_*.py'
  apt_install shellcheck; check shellcheck deploy/pgbackrest/backup.sh deploy/test_pgbackrest.sh deploy/test_selfhost_database.sh deploy/test_selfhost_restore.sh deploy/test_console_caddy.sh deploy/test_console_swap.sh deploy/console-host/swap.sh
  check sh deploy/test_pgbackrest.sh # backup.sh round trip: backups, restore tests, a point-in-time restore (postgres:17 container)
  check sh deploy/test_selfhost_database.sh # pbh's PostgreSQL, backup places and Garage on real software (Ubuntu and Debian containers)
  check sh deploy/test_selfhost_restore.sh # a backup of one machine restored onto an empty one: same rows, keys and settings
  check sh deploy/test_console_caddy.sh # the console host's Caddyfile in release.yml's Caddy: adapts, both logs keep no credential
  check sh deploy/test_console_swap.sh # a console deploy answers every request, and a broken new slot changes nothing
  d=$(ls server/internal/db/migrations | sed -n 's/^\([0-9][0-9]*\)_.*/\1/p' | sort | uniq -d)
  [ -z "$d" ] || { echo "duplicate migration numbers: $d"; failed=1; }
  check python3 -m unittest discover -s tools/probe -p 'test_*.py'; check bash tools/probe/test_probe.sh
  for t in tools/probe/device/test_*.sh; do check sh "$t"; done # the probe device's installer, network and scheduling scripts
  in_dir tools python3 -m unittest test_progress
  status_tests
  marketing_tests
  check python3 -m unittest discover -s tools/hooks -p 'test_pre_push.py' # builds tiny fake modules with the runner's Go
}

prepush_job() { # the pre-push hook's checks of the changed packages, on a CI machine started for that push
  install_go
  export STATICCHECK_CACHE=$HOME/.cache/go-build/staticcheck # in the directory the job's cache keeps
  if grep -q '"OpenAPI types"' .pb-prepush-plan.json; then install_bun console; fi
  step "build, vet, static analysis and generated files of the push"
  check python3 tools/hooks/pre-push --check-tree @.pb-prepush-plan.json
}

dev_job() {
  install_go; install_bun console; install_node
  npm install --silent --prefix /tmp/pw playwright-core@1.65.1
  node /tmp/pw/node_modules/playwright-core/cli.js install --with-deps chromium >/tmp/pw-install.log 2>&1 || tail -n 20 /tmp/pw-install.log
  PW_MODULE=/tmp/pw/node_modules/playwright-core/index.mjs check tools/dev-check.sh
}

e2e_job() { # e2e (TestE2ECore, with the PR-06 throughput run when THROUGHPUT is set) or e2e-multi (tools/e2e/run.sh)
  shard_plan # SHARD/SHARDS (a shard job) set RUN to the shard's update-matrix cells
  install_go
  start_postgres pg 5432 e2e_test || failed=1
  export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/e2e_test?sslmode=disable'
  [[ $RUN != *TestE2EAppCore* ]] || start_garage || failed=1 # where its problem report is uploaded
  if [ "$job" = e2e-multi ]; then
    apt_install postgresql-client # tools/e2e/run.sh's revoke check and failure diagnostics run psql on this machine; the image has none (psql: command not found failed the stage)
    E2E_STAGES='pair exec installpair multi' check tools/e2e/run.sh; return
  fi
  echo "127.0.0.1 e2e-server.example.test" | sudo tee -a /etc/hosts >/dev/null # the edge's control client dials the server by name
  sudo sysctl -w net.ipv4.ip_unprivileged_port_start=80 >/dev/null # the edge serves HTTP and HTTPS on 80 and 443
  cd server || exit 2
  # TestE2ECore takes 22-29 min and CircleCI's free plan ends a job at 60 min, so a retry cannot fit after a late failure and
  # would be killed before the summary and artifacts are saved: no retries, and a go test -timeout that ends the job in time.
  local tags=(); [[ $RUN != *TestE2ECoreEdition* ]] || tags=(-tags coreedition) # the server without server/ee
  PB_TESTWRAPPER_MAX_RETRIES=0 PAPERBOAT_E2E_CORE=1 PAPERBOAT_E2E_THROUGHPUT=${THROUGHPUT:+1} python3 "$wrapper" --save "$events/core.jsonl" go test -count=1 -timeout 50m -v "${tags[@]}" -run "${RUN:-^TestE2ECore$}" ./ee/e2e | tee /tmp/core.log
  [ "${PIPESTATUS[0]}" = 0 ] || failed=1
  if [ -z "$RUN" ]; then
    grep -q -- '^--- PASS: TestE2ECore ' /tmp/core.log || { echo "TestE2ECore did not pass (skipped or missing)"; failed=1; } # a skipped test exits 0
  elif [[ $RUN == *update-matrix* ]]; then
    # An e2e shard (tools/ci-shard-circle.py e2e): its matrix cells must have run; a -run that matches nothing is green but empty.
    grep -qE -- '--- (PASS|FAIL|SKIP): TestE2ECore/update-matrix/' /tmp/core.log || { echo "e2e shard ran no update-matrix cells for -run $RUN"; failed=1; }
  else
    grep -q -- '^--- PASS: ' /tmp/core.log || { echo "no end-to-end test passed for -run $RUN"; failed=1; }
  fi
}

skew_job() { # tools/device-smoke/skew_check.sh runs the same two stages on a host over ssh; here they run on this machine
  install_go; apt_install postgresql-client
  start_postgres skewpg 5432 postgres || { failed=1; return; }
  printf '%s' 'postgres://postgres:postgres@localhost:5432/lane_test?sslmode=disable' > "$HOME/.pb-test-pg-dsn"
  git fetch -q --tags origin || true
  local prev prev_sha dest=pb-skew/ci
  prev=$(git tag | grep -E '^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)$' | grep -vxF "$RUN" | sort -V | tail -n1)
  [ -n "$prev" ] || { echo "skew: no previous release tag to test against"; failed=1; return; }
  prev_sha=$(git rev-parse "$prev^{commit}") || { failed=1; return; }
  rm -rf "${HOME:?}/$dest"; mkdir -p "$HOME/$dest/head" "$HOME/$dest/previous-src" "$HOME/$dest/previous"
  git archive HEAD -- . ':!console' ':!marketing' ':!admin' | tar x -C "$HOME/$dest/head"
  git archive "$prev_sha" -- . ':!console' ':!marketing' ':!admin' | tar x -C "$HOME/$dest/previous-src"
  echo "skew: previous release $prev ($prev_sha) against this commit"
  GITHUB_SHA=$(git rev-parse HEAD) PREV_SHA=$prev_sha bash tools/device-smoke/skew_run.sh "$dest" || failed=1
}

skip_audit() { # No silent skips: a Go test that skipped in every step and ran in none fails, unless tools/skip-allowlist.txt names where it runs.
  # A narrowed run skips most tests by design, so only full runs are audited (a narrowed one has RUN set).
  [ -z "$RUN" ] || { echo "skip audit: a narrowed run is not audited"; return 0; }
  # A module whose group reused a green result (tools/ci_reuse.py) saved no events: it was audited when it ran, with these inputs.
  compgen -G 'gotest-events/*/*.jsonl' >/dev/null || { echo "skip audit: every Go module reused its green result, nothing to audit"; return 0; }
  check python3 tools/skip-audit.py tools/skip-allowlist.txt tools/skip-baseline.txt gotest-events/*/*.jsonl
}

scim_job() { # our SCIM server against scim2-tester and a real authentik, and our Google reader against Google's published description
  local key secret password py=/tmp/scim2-tester/bin/python
  key=$(openssl rand -hex 32) secret=$(openssl rand -hex 32) password=$(openssl rand -hex 16)
  install_go
  start_postgres pg 5432 lane_test || failed=1
  docker exec pg createdb -U postgres authentik || failed=1
  export PAPERBOAT_TEST_DATABASE_DSN='postgres://postgres:postgres@localhost:5432/lane_test?sslmode=disable&statement_timeout=600000'
  step "scim2-tester"
  apt_install python3-venv
  python3 -m venv /tmp/scim2-tester && check $py -m pip install -q scim2-tester==0.6.6 scim2-client==0.14.1 scim2-models==0.12.7 httpx2==2.18.4
  step "authentik"
  local part image=ghcr.io/goauthentik/server:2026.11.1@sha256:14657b22a2a406c7f33bf4884c6bef5ae69ac328fd9e8df183adccd9b28f1c9d
  for part in server worker; do
    docker run -d --name "authentik-$part" --shm-size 512m --add-host host.docker.internal:host-gateway $([ $part = worker ] || echo -p 127.0.0.1:9000:9000) \
      -e AUTHENTIK_POSTGRESQL__HOST=host.docker.internal -e AUTHENTIK_POSTGRESQL__NAME=authentik -e AUTHENTIK_POSTGRESQL__USER=postgres \
      -e AUTHENTIK_POSTGRESQL__PASSWORD=postgres -e AUTHENTIK_SECRET_KEY="$secret" -e AUTHENTIK_BOOTSTRAP_TOKEN="$key" -e AUTHENTIK_BOOTSTRAP_PASSWORD="$password" \
      -e AUTHENTIK_BOOTSTRAP_EMAIL=admin@example.test -e AUTHENTIK_WEB__BASE_URL=http://127.0.0.1:9000 -e AUTHENTIK_DISABLE_UPDATE_CHECK=true -e AUTHENTIK_ERROR_REPORTING__ENABLED=false \
      "$image" $part >/dev/null || failed=1
  done
  # Ready: the bootstrap token works and the worker made the default SCIM mappings.
  local ready="http://127.0.0.1:9000/api/v3/propertymappings/provider/scim/?managed=goauthentik.io/providers/scim/group"
  for _ in $(seq 300); do curl -fsS -H "Authorization: Bearer $key" "$ready" 2>/dev/null | grep -q '"pk"' && break; sleep 1; done
  curl -fsS -H "Authorization: Bearer $key" "$ready" | grep -q '"pk"' || { docker logs --tail 80 authentik-server; docker logs --tail 80 authentik-worker; failed=1; }
  step "go test"
  cd "$root/server" || exit 2
  PAPERBOAT_TEST_SCIM2_TESTER_PYTHON=$py PAPERBOAT_TEST_AUTHENTIK_URL=http://127.0.0.1:9000 PAPERBOAT_TEST_AUTHENTIK_TOKEN=$key PAPERBOAT_TEST_AUTHENTIK_SEES_US_AS=host.docker.internal \
    PAPERBOAT_TEST_GOOGLE_DISCOVERY=1 PB_TESTWRAPPER_MAX_RETRIES=0 \
    check run_go scim --verbose -count=1 -timeout 25m -run "${RUN:-^TestPostgresSCIMProof|^TestGoogleDescription}" ./ee/teamidentity
  # A skip exits 0: they must have passed here.
  for part in TestPostgresSCIMProofScim2Tester TestPostgresSCIMProofAuthentik TestGoogleDescriptionIsCurrent; do
    [ -n "$RUN" ] || grep -q "\"Action\":\"pass\".*\"Test\":\"$part\"" "$events/scim.jsonl" || { echo "$part skipped or did not pass"; failed=1; }
  done
  [ $failed = 0 ] || docker logs --tail 150 authentik-worker
}

platform_job() { # macOS and Windows: build, vet and test shared or cli; Go is .go-version's, from actions/setup-go or tools/go-ensure.sh
  local module=${MODULE:?} packages=${PACKAGES:-./...}
  install_go
  cd "$root/$module" || exit 2
  if [ "${SHARED_STEPS:-true}" = true ]; then step "go build"; check go build ./...; step "go vet"; check go vet ./...; fi
  step "tests"
  if [ "${RUNNER_OS:-}" = Windows ]; then
    EVENTS="$RUNNER_TEMP/gotest-events" check "$root/tools/win-test.sh" # the unelevated token plus an elevated pass
    return
  fi
  # A package list given by hand (a shard of tools/ci-shards.py) may name packages this OS excludes by build constraints, which go test
  # refuses as "setup failed": keep the packages that have tests here. No package left means nothing to run.
  if [ "$packages" != "./..." ]; then
    packages=$(go list -e -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' $packages)
    [ -n "$packages" ] || { echo "no test packages for ${RUNNER_OS:-this OS} in this shard"; return 0; }
  fi
  # shellcheck disable=SC2086 # RACE and the package list are word lists
  check python3 "$wrapper" --save "$RUNNER_TEMP/gotest-events/${RUNNER_OS:-local}.jsonl" go test ${RACE:-} -timeout 15m -count "$COUNT" ${RUN:+-v -run "$RUN"} $packages
}

macos_root_job() { # the cli tests that skip unless root, under sudo on macOS (Linux runs them in cli_extras); its own job, so shards never repeat it
  mkdir -p "$RUNNER_TEMP/gotest-events"
  step "cli tests that need root (under sudo)"
  PB_TESTWRAPPER_SAVE="$RUNNER_TEMP/gotest-events/macOS-root.jsonl" check tools/cli-root-tests.sh ${RUN:+-v -run "$RUN"}
}

# junit_results: one JUnit XML per saved events file, for CircleCI's store_test_results. A report that cannot be written only warns.
junit_results() {
  [ -n "${CIRCLECI:-}" ] || return 0
  local f
  for f in "$events"/*.jsonl; do
    [ -s "$f" ] || continue
    # grep: the saved stream may hold non-JSON lines, which gotestsum refuses
    GOWORK=off go run gotest.tools/gotestsum@v1.13.0 --junitfile "/tmp/ci-results/$(basename "$f" .jsonl).xml" --raw-command -- grep '^{' "$f" >/dev/null ||
      echo "WARNING: no JUnit report for $f"
  done
}

case $job in
  shared | cli | relay | edge | helper | server) go_module ;;
  console | admin) bun_module ;;
  scim) scim_job ;; # the team directory (server/ee/teamidentity) against programs of others
  core-web) check tools/test-web-images.sh ;; # the core image with both web apps, every page opened against it
  smoke) smoke_job ;;
  visual) visual_job ;; # two commits' console and admin, pixel by pixel; only when named
  policy) policy_job ;;
  dev) dev_job ;; # make dev, only when named
  prepush) prepush_job ;;
  e2e | e2e-multi) e2e_job ;;
  skip-audit) skip_audit ;;
  platform) platform_job ;;
  macos-root) macos_root_job ;;
  skew) skew_job ;; # the previous release against this commit; only when named
  release) check tools/release-rehearsal.sh ;; # the whole release deploy, three runs (deploy/README.md "Release deploy"); only when named
  *) echo "ci-job: unknown job '$job'" >&2; exit 2 ;;
esac
junit_results
[ -z "$red" ] || printf '\nci-job: FAILED:\n%s' "$red"
exit $failed
