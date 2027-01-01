#!/usr/bin/env bash
# Fails unless the release holds exactly the built files, by the digests GitHub reports.
# usage (a release workflow step, from cli/): bash ../tools/release/verify-release-assets.sh
# env: RUNNER_TEMP RELEASE_VERSION PAPERBOAT_GITHUB_REPOSITORY GH_TOKEN
set -euo pipefail
gh release view "$RELEASE_VERSION" --repo "$PAPERBOAT_GITHUB_REPOSITORY" --json tagName,assets > "$RUNNER_TEMP/release.json"
python3 - "$RUNNER_TEMP/release.json" "$RUNNER_TEMP/candidate-artifacts" "$RUNNER_TEMP/release-sums" <<'PY'
import hashlib
import json
import os
import pathlib
import sys

release = json.loads(pathlib.Path(sys.argv[1]).read_text())
roots = [pathlib.Path(path) for path in sys.argv[2:]]
release_version = os.environ['RELEASE_VERSION']
repository = os.environ['PAPERBOAT_GITHUB_REPOSITORY']
if release.get('tagName') != release_version:
    raise SystemExit(f'GitHub release tag is {release.get("tagName")!r}, expected {release_version!r}')
expected = {path.name: path for root in roots for path in root.iterdir() if path.is_file()}
assets = {asset['name']: asset for asset in release.get('assets', [])}
if set(assets) != set(expected):
    raise SystemExit(f'GitHub asset set is {sorted(assets)}, expected {sorted(expected)}')
for name, path in expected.items():
    asset = assets[name]
    digest = asset.get('digest')
    if asset.get('size') != path.stat().st_size:
        raise SystemExit(f'GitHub asset size mismatch: {name}')
    if not digest:
        raise SystemExit(f'GitHub API did not return a digest for {name}')
    expected_digest = 'sha256:' + hashlib.sha256(path.read_bytes()).hexdigest()
    if digest != expected_digest:
        raise SystemExit(f'GitHub asset digest mismatch: {name}')
PY
