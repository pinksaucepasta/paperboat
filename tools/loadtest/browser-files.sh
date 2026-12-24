#!/usr/bin/env bash
# Times files between a browser and a machine: the console's own page code in Chrome, a real edge with the production terminal
# cap and a real machine, on one Linux runner (never a shared host: it shapes loopback with tc and needs sudo). Key echoes of the
# uploading terminal and of another one are timed meanwhile. Run it in the checkout to measure; LABEL names the lines it prints.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/../.."
work=$(mktemp -d)
trap 'sudo tc qdisc del dev lo root 2>/dev/null || true; kill "${edge:-}" 2>/dev/null || true; rm -rf "$work"' EXIT
(cd cli && go test -c -tags load -o "$work/machine.test" ./cmd/browserterminal-wasm)
(cd edge && go test -c -tags load -o "$work/edge.test" ./internal/runtime)
(cd console && bun install --frozen-lockfile && bun run terminal:wasm)
mkdir "$work/tools" "$work/run" && (cd "$work/tools" && bun add playwright-core@1.49.1)
sudo ip link set lo mtu 1500
export PAPERBOAT_DRAIN_DIR=$work/run PAPERBOAT_FILES_CONTROL=127.0.0.1:18480 PAPERBOAT_DRAIN_MACHINE_TEST_BINARY=$work/machine.test
export PLAYWRIGHT=$work/tools/node_modules/playwright-core/index.mjs
(cd edge/internal/runtime && exec "$work/edge.test" -test.run='^TestBrowserFilesLoad$' -test.v -test.timeout=59m) &
edge=$!
bun tools/loadtest/browser-files/drive.ts
wait "$edge"
