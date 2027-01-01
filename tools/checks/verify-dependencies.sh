#!/bin/sh
# usage: tools/checks/verify-dependencies.sh server|edge
# Holds the module to the versions of the dependencies its security rests on.
set -eu

module=${1:?module}
cd "$(dirname -- "$0")/../../$module"

require_module() {
  actual=$(GOTOOLCHAIN=local go list -m -f '{{.Version}}' "$1")
  [ "$actual" = "$2" ] || { echo "dependency mismatch: $1 is $actual, want $2" >&2; exit 1; }
}

case $module in
  server)
    export GOWORK=off # the versions of server/go.mod, not the workspace's
    require_module golang.org/x/crypto v0.60.0
    require_module github.com/realclientip/realclientip-go v1.0.0
    ;;
  edge)
    require_module github.com/quic-go/quic-go v0.61.0
    ;;
  *) echo "verify-dependencies.sh: no pins for module $module" >&2; exit 2 ;;
esac

echo "$module dependencies: valid"
