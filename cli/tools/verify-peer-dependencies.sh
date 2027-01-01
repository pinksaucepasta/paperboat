#!/bin/sh
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"
# The pins are the versions cli/go.mod requires, before its replace lines (the tailscale and quic-go forks).
# The pins are cli/go.mod's: in the workspace another module (server) raises go-systemd to v22.7.0.
export GOWORK=off

command -v rg >/dev/null 2>&1 || {
  echo "peer dependencies: rg is required" >&2
  exit 2
}

require_module() {
  path=$1
  version=$2
  actual=$(go list -m -f '{{.Version}}' "$path")
  [ "$actual" = "$version" ] || {
    echo "peer dependency mismatch: $path is $actual, want $version" >&2
    exit 1
  }
}

require_module github.com/adrg/xdg v0.5.3
require_module github.com/coreos/go-systemd/v22 v22.6.0
require_module github.com/google/renameio/v2 v2.0.2
require_module github.com/quic-go/quic-go v0.61.0
require_module github.com/tailscale/peercred v0.0.0-20250107143737-35a0c7bd7edc
require_module github.com/tailscale/squibble v0.0.0-20260411062017-141f5d618bc4
require_module go.uber.org/goleak v1.3.0
require_module golang.org/x/crypto v0.61.0
require_module howett.net/plist v1.0.1
require_module pgregory.net/rapid v1.3.0
require_module tailscale.com v1.103.0-pre.0.20260924185624-d229a06f9a4b
modules=$(go list -m all)
if printf '%s\n' "$modules" | grep -q '^github.com/tailscale/tailcat '; then
  echo "Tailcat module must not reenter the dependency graph" >&2
  exit 1
fi
if rg -n --glob '*.go' '^[[:space:]]*([[:alnum:]_.]+[[:space:]]+)?"github.com/tailscale/tailcat(/[^"]*)?"' internal cmd; then
  echo "Tailcat imports must use the owned mesh integration" >&2
  exit 1
fi

v3_edges=$(go mod graph | awk '$2 ~ /^github.com\/pion\/transport\/v3@/ { print }')
[ -z "$v3_edges" ] || {
  echo "pion/transport/v3 is back in the module graph:" >&2
  printf '%s\n' "$v3_edges" >&2
  exit 1
}

compiled_packages=$(go list -deps -test ./...)
if printf '%s\n' "$compiled_packages" | grep -q '^github.com/pion/transport/v3\($\|/\)'; then
  echo "pion/transport/v3 entered the compiled package graph" >&2
  exit 1
fi

if rg -n --glob '*.go' 'github\.com/pion/(turn|mdns)|github\.com/pion/transport/v3' .; then
  echo "owned source imports a forbidden Pion package" >&2
  exit 1
fi

if rg -n --glob '*.go' 'github\.com/gorilla/websocket' .; then
  echo "owned source imports forbidden Gorilla WebSocket package" >&2
  exit 1
fi

if printf '%s\n' "$compiled_packages" | grep -q '^github.com/gorilla/websocket$'; then
  echo "Gorilla WebSocket entered the compiled package graph" >&2
  exit 1
fi

if rg -n --glob '*.go' '\.(UnsafeKey|Cipher|SetNonce)\(' internal/peertransport; then
  echo "owned E2EE source uses a forbidden Noise cipher API" >&2
  exit 1
fi

# Extracted assembly imports are deliberate and must retain ownership annotations.
# Other source-policy rules apply to mesh too; it is production source now.
"$root/../tools/checks/verify-source-policy.sh" cli
echo "peer dependencies: valid"
