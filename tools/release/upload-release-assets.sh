#!/usr/bin/env bash
# Uploads the assets the release is missing; refuses one that differs.
# usage (a release workflow step, from cli/): bash ../tools/release/upload-release-assets.sh
# env: RUNNER_TEMP RELEASE_VERSION PAPERBOAT_GITHUB_REPOSITORY GH_TOKEN
set -euo pipefail
for file in "$RUNNER_TEMP/candidate-artifacts/"* "$RUNNER_TEMP/release-sums/"*; do
  gh release view "$RELEASE_VERSION" --repo "$PAPERBOAT_GITHUB_REPOSITORY" --json tagName,isDraft,assets > "$RUNNER_TEMP/release-upload.json"
  decision=$(python3 - "$RUNNER_TEMP/release-upload.json" "$file" <<'PYUPLOAD'
import hashlib, json, pathlib, sys
release = json.loads(pathlib.Path(sys.argv[1]).read_text())
path = pathlib.Path(sys.argv[2])
assets = [item for item in release['assets'] if item['name'] == path.name]
if len(assets) > 1:
    raise SystemExit('duplicate release asset')
if assets:
    asset = assets[0]
    if asset.get('size') != path.stat().st_size or asset.get('digest') != 'sha256:' + hashlib.sha256(path.read_bytes()).hexdigest():
        raise SystemExit('existing immutable release asset differs from qualified bytes')
    print('present')
elif not release['isDraft']:
    raise SystemExit('published release is missing a qualified product; immutable release cannot be changed')
else:
    print('upload')
PYUPLOAD
  )
  if [ "$decision" = upload ]; then
    # An ambiguous successful upload is recognized on the next attempt.
    uploaded=false
    for attempt in 1 2 3; do
      if timeout --signal=TERM 300 gh release upload "$RELEASE_VERSION" "$file" --repo "$PAPERBOAT_GITHUB_REPOSITORY"; then uploaded=true; break; fi
      gh release view "$RELEASE_VERSION" --repo "$PAPERBOAT_GITHUB_REPOSITORY" --json assets > "$RUNNER_TEMP/release-upload.json"
      if python3 - "$RUNNER_TEMP/release-upload.json" "$file" <<'PYRETRY'
import hashlib, json, pathlib, sys
path = pathlib.Path(sys.argv[2])
assets = [item for item in json.loads(pathlib.Path(sys.argv[1]).read_text())['assets'] if item['name'] == path.name]
raise SystemExit(0 if len(assets) == 1 and assets[0].get('size') == path.stat().st_size and assets[0].get('digest') == 'sha256:' + hashlib.sha256(path.read_bytes()).hexdigest() else 1)
PYRETRY
      then uploaded=true; break; fi
      if [ "$attempt" -lt 3 ]; then sleep $((attempt * 10)); fi
    done
    test "$uploaded" = true || { echo 'Qualified product upload failed; rerun failed jobs to reuse artifact bytes.' >&2; exit 1; }
  fi
done
