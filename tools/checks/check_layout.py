#!/usr/bin/env python3
"""Fails when a tracked file does not belong where it is: every program and web package has the same top level.

Usage: tools/checks/check_layout.py          (run by tools/ci/job.sh policy)
"""
import subprocess
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
GO = ("cli", "server", "relay", "edge", "helper")
GO_TOP = {"cmd", "internal", "deploy", "docs", "tools", "testdata", "README.md", "LICENSE", "go.mod", "go.sum", ".gitignore"}
GO_EXTRA = {"server": {"ee", "sqlc.yaml"}, "cli": {"appcore", "upstream", "sqlc.yaml"}}
WEB = ("console", "admin", "marketing", "status", "brand", "packages/ui")
SCRIPTS = (".js", ".mjs", ".cjs", ".ts", ".mts", ".py", ".sh")
# What the tools of a web package read from its top level; worker.ts is wrangler's `main`.
WEB_CONFIG = {"astro.config.mjs", "eslint.config.mjs", "instrumentation-client.ts", "instrumentation.ts", "next.config.ts",
              "postcss.config.mjs", "proxy.ts", "sentry.edge.config.ts", "sentry.server.config.ts", "worker.ts"}
ONCE = ("renovate.json", "Makefile", ".dockerignore")


def problems(paths: list[str]) -> list[str]:
    found = set()
    for path in paths:
        parts = path.split("/")
        if parts[0] in GO and len(parts) > 1 and parts[1] not in GO_TOP | GO_EXTRA.get(parts[0], set()):
            found.add(f"{parts[0]}/{parts[1]}: not a top-level name of a Go program")
        for package in WEB:
            name = path.removeprefix(package + "/")
            if name != path and "/" not in name and name.endswith(SCRIPTS) and name not in WEB_CONFIG:
                found.add(f"{path}: a script at the top of a web package; move it into tools/ or src/")
        if parts[-1].split(".")[0] == "README" and not path.endswith(".md"):
            found.add(f"{path}: a README is a .md file")
        if parts[-1] in ONCE and len(parts) > 1:
            found.add(f"{path}: there is one {parts[-1]}, at the repository root")
    found |= {f"{name}: missing at the repository root" for name in ONCE if name not in paths}
    return sorted(found)


def main() -> int:
    listed = subprocess.run(["git", "-C", str(REPO), "ls-files", "-z"], capture_output=True, check=True, text=True).stdout
    found = problems([path for path in listed.split("\0") if path])
    print("\n".join(found) or "OK: the repository has its layout")
    return 1 if found else 0


if __name__ == "__main__":
    sys.exit(main())
