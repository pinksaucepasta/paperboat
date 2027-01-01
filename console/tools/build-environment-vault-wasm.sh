#!/usr/bin/env bash
# Builds the browser ENV vault WASM from cli/cmd/environmentvault-wasm with standard Go. Never TinyGo: its code runs the
# vault password's Argon2id far too slowly. Skipped while the outputs are newer than their sources.
set -euo pipefail

console_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
cli_dir="$console_dir/../cli"
assets_dir="$console_dir/public/environment-vault"
tmp="$(mktemp -d "${TMPDIR:-/tmp}/pb-environmentvault.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT

command -v go >/dev/null || { echo "build-environment-vault-wasm: Go is required (see go.work)" >&2; exit 1; }
if [ -f "$assets_dir/environment-vault.wasm" ] &&
  [ -z "$(find "$cli_dir/cmd/environmentvault-wasm" "$cli_dir/internal/dotenv" "$cli_dir/internal/environmente2ee" "$cli_dir/internal/recording" "$cli_dir/internal/storedmanifest" "$cli_dir/../shared/hybridkem" "$cli_dir/../shared/recipe" "$cli_dir/../shared/recording" "$cli_dir/../shared/storedfiles" "$cli_dir/../shared/vaultprotocol" -name '*.go' -newer "$assets_dir/environment-vault.wasm" -print -quit)" ] &&
  [ "${BASH_SOURCE[0]}" -ot "$assets_dir/environment-vault.wasm" ]; then
  exit 0
fi

(cd "$cli_dir" && GOOS=js GOARCH=wasm go build -trimpath -ldflags='-s -w' -o "$tmp/environment-vault.wasm" ./cmd/environmentvault-wasm)
glue="$(go env GOROOT)/lib/wasm/wasm_exec.js"
install -m 0644 "$tmp/environment-vault.wasm" "$assets_dir/environment-vault.wasm"
install -m 0644 "$glue" "$assets_dir/wasm_exec.js"
