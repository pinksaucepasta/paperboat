#!/usr/bin/env bash
# The two skew stages, run ON the machine that has Docker, PostgreSQL and Go (tools/device-smoke/skew_check.sh ships this file
# to a host over ssh; tools/ci-job.sh skew runs it on a CI machine). Usage, with GITHUB_SHA, PREV_SHA, SKEW_CHECK_ONLY in the environment:
#   skew_run.sh <dest>      dest is relative to $HOME: dest/head (this commit's source), dest/previous-src (the previous release's source)
# Needs $HOME/.pb-test-pg-dsn (a DSN of a PostgreSQL that may create databases). Exit 0 both stages passed, 4 only client skew
# failed, 8 only schema skew failed, 12 both; any other non-zero proves nothing.
set -euo pipefail
umask 022
# A cache of this run only: no other job on the host can clean it away mid-build.
export GOCACHE=$(mktemp -d "$HOME/pb-skew/gocache.XXXXXX")
trap 'rm -rf "$GOCACHE"' EXIT
dest="$HOME/$1" worktree=${1##*/}
gobin=$(bash "$dest/head/tools/go-ensure.sh") || exit 1
export PATH=$gobin:$PATH GOTOOLCHAIN=local CGO_ENABLED=0
# The previous release's pb, edge, relay and self-host harness, built from its own source.
b=github.com/pinksaucepasta/paperboat/cli/internal/buildinfo
cd "$dest/previous-src/cli" && go build -trimpath -ldflags "-X $b.Version=dev-previous -X $b.Commit=$PREV_SHA -X $b.ProtocolVersion=1" -o "$dest/previous/pb" ./cmd/pb
cd "$dest/previous-src/edge" && go build -trimpath -o "$dest/previous/paperboat-edge" ./cmd/paperboat-edge
cd "$dest/previous-src/relay" && go build -trimpath -o "$dest/previous/paperboat-relay" ./cmd/paperboat-relay
cd "$dest/previous-src/relay" && go test -c -o "$dest/previous/selfhost-node.test" ./selfhost
# pbh: the binary, and its server-facing client code as a test binary the e2e runs against the HEAD server.
cd "$dest/previous-src/helper" && go build -trimpath -o "$dest/previous/pbh" ./cmd/pbh
# A previous release without the probe test gets no binary; the e2e then skips the probe.
if grep -q "func TestPbhServerProbe" "$dest"/previous-src/helper/internal/containers/*_test.go; then
  cd "$dest/previous-src/helper" && go test -c -o "$dest/previous/pbh-probe.test" ./internal/containers
fi
# Host prep tools/ci-job.sh e2e does on its machine: the server's test name and low ports for the edge.
grep -q ' e2e-server.example.test$' /etc/hosts || echo "127.0.0.1 e2e-server.example.test" | sudo -n tee -a /etc/hosts >/dev/null
sudo -n sysctl -q net.ipv4.ip_unprivileged_port_start=80
# A fresh database for this run, like tools/remote-test.sh.
base=$(cat "$HOME/.pb-test-pg-dsn") db="lane_skew_$(tr -c 'A-Za-z0-9' _ <<<"$worktree")test"
psql "${base%%lane_test*}postgres?sslmode=disable" -qc "drop database if exists \"$db\" with (force)" -c "create database \"$db\""
admin="${base%%lane_test*}postgres?sslmode=disable"
# Both stages always run (checks never fail fast). Exit 4 = only client skew failed, 8 = only schema skew failed,
# 12 = both; any other non-zero (a setup step under set -e, ssh) proves nothing.
rc=0
if [ "${SKEW_CHECK_ONLY:-}" != schema ]; then
  # An update moves the console and admin panel after the server: the previous ones must work with this server's API.
  python3 "$dest/head/tools/api_compat.py" "$dest/previous-src/server/docs/openapi.json" "$dest/head/server/docs/openapi.json" | tee "$dest/api-skew.log" || rc=$((rc | 4))
  cd "$dest/head/server"
  PAPERBOAT_E2E_CORE=1 PAPERBOAT_E2E_PREVIOUS="$dest/previous" PAPERBOAT_TEST_DATABASE_DSN="${base/lane_test\?/$db?}" \
    nice go test -count=1 -timeout 60m -v -run '^TestE2ECore$' ./ee/e2e | tee "$dest/skew.log" \
    && grep -q -- '^--- PASS: TestE2ECore ' "$dest/skew.log" || rc=$((rc | 4))
fi
# Schema skew: the previous release's own server (and pb, edge, relay) on a database migrated by this commit, as
# after a deploy that ran migrations and then rolled the server back. Its TestE2ECore covers readyz, machine
# auth, peer config and the edge snapshot. Its migrate step is a no-op on the newer schema.
sdb="${db%test}schema_test" sdsn="${base/lane_test\?/${db%test}schema_test?}"  # test DSNs must end in _test
psql "$admin" -qc "drop database if exists \"$sdb\" with (force)" -c "create database \"$sdb\""
cd "$dest/head/server"
if PAPERBOAT_DATABASE_DSN="$sdsn" go run ./ee/cmd/paperboat-server migrate; then
  cd "$dest/previous-src/server"
  PAPERBOAT_E2E_CORE=1 PAPERBOAT_TEST_DATABASE_DSN="$sdsn" \
    nice go test -count=1 -timeout 60m -v -run '^TestE2ECore$' ./ee/e2e | tee "$dest/schema-skew.log" \
    && grep -q -- '^--- PASS: TestE2ECore ' "$dest/schema-skew.log" || rc=$((rc | 8))
else
  echo "schema-skew: migrating to this commit's schema failed" >&2
  rc=$((rc | 8))
fi
[ $((rc & 4)) = 0 ] || echo "skew-check: FAIL client skew (previous pb/edge/relay/console/admin vs this server), see $dest/skew.log and $dest/api-skew.log" >&2
[ $((rc & 8)) = 0 ] || echo "skew-check: FAIL schema skew (previous server on this commit's schema), see $dest/schema-skew.log" >&2
exit "$rc"
