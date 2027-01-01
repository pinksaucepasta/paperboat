#!/bin/sh
# usage: server/tools/generate.sh [--check]
# Regenerates internal/db/dbsqlc from the migrations and queries; --check fails when that changed anything.
set -eu
cd "$(dirname -- "$0")/.."
before=$(git diff -- internal/db/dbsqlc)
mkdir -p .build
# sqlc's parser input: the Goose Up sections without the schema qualifier
for f in $(ls internal/db/migrations/*.sql | sort -t/ -k4n); do sed -e '/^-- +goose Down/,$d' -e 's/paperboat\.//g' "$f"; echo; done |
  cat - internal/db/unread.sql > .build/sqlc-schema.sql
GOTOOLCHAIN=local go run github.com/sqlc-dev/sqlc/cmd/sqlc@v1.30.0 generate
[ "${1:-}" != --check ] || [ "$(git diff -- internal/db/dbsqlc)" = "$before" ] || {
  echo "generated sqlc output is stale; run server/tools/generate.sh" >&2
  git diff -- internal/db/dbsqlc
  exit 1
}
