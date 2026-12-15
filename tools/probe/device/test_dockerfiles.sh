#!/bin/sh
# Every file a probe Dockerfile COPYs exists in the repository and is let through by the Dockerfile's own .dockerignore (build context: the repository root).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
exec python3 - "$here/../../.." "$here" <<'PY'
import fnmatch, os, shlex, sys
root, here = sys.argv[1:3]
bad = []
for name in ("canary-controller", "browser-canary"):
    lines = [l.strip() for l in open(f"{here}/{name}.Dockerfile") if l.strip().startswith("COPY ")]
    rules = [l.strip() for l in open(f"{here}/{name}.Dockerfile.dockerignore") if l.strip() and not l.startswith("#")]
    def allowed(path):  # the last matching rule wins; a directory rule covers only the files directly in it (the original files list their subdirectory files one by one)
        ok = True
        for r in rules:
            neg, pat = r.startswith("!"), r.lstrip("!").rstrip("/")
            if pat == "*" or fnmatch.fnmatch(path, pat) or (path.startswith(pat + "/") and "/" not in path[len(pat) + 1:]):
                ok = neg
        return ok
    for line in lines:
        *sources, dest = shlex.split(line)[1:]
        for src in sources:
            if not os.path.exists(f"{root}/{src}"):
                bad.append(f"{name}: {src} does not exist")
            elif not allowed(src):
                bad.append(f"{name}: {src} is excluded by its .dockerignore")
if bad:
    print("\n".join(bad)); sys.exit(1)
print("ok")
PY
