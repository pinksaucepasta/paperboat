#!/usr/bin/env bash
# Fails unless the candidate folder holds exactly the five products.
# usage (a release workflow step, from cli/): bash ../tools/release/check-candidate-set.sh
# env: RUNNER_TEMP
set -euo pipefail
python3 - "$RUNNER_TEMP/candidate-artifacts" <<'PY'
import pathlib
import sys

root = pathlib.Path(sys.argv[1])
entries = list(root.iterdir())
if any(not item.is_file() or item.is_symlink() for item in entries):
    raise SystemExit("candidate artifact directory contains a non-regular entry")
expected = {
    "pb-darwin-arm64",
    "pb-linux-amd64",
    "pb-linux-arm64",
    "pb-windows-amd64.exe",
    "pb-windows-arm64.exe",
}
actual = {item.name for item in entries}
if actual != expected:
    raise SystemExit(f"candidate artifact set is {sorted(actual)}, expected {sorted(expected)}")
if any(not (root / name).is_file() or (root / name).is_symlink() or (root / name).stat().st_size == 0 for name in expected):
    raise SystemExit("candidate contains a missing, empty, or unsafe package")
PY
