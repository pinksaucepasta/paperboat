#!/usr/bin/env python3
"""Which checks a pull request needs (.github/workflows/pr.yml): reads changed paths on stdin, prints outputs for $GITHUB_OUTPUT."""
import json, sys

GO = ("cli", "server", "shared", "relay", "edge", "helper")
WEB = ("console", "admin", "marketing", "status")
# A change here can break every module, or the checks themselves.
EVERY_GO = ("shared/", "tools/", ".github/", "go.work", ".go-version")
EVERY_WEB = ("packages/", "brand/", "tools/", ".github/", "package.json", "bun.lock", "turbo.json")
APP = ("app/", "cli/appcore/", "shared/", ".github/actions/android-apk/")


def plan(paths):
    def touched(prefixes):
        return any(p.startswith(prefixes) for p in paths)

    go = [m for m in GO if touched(EVERY_GO) or touched((m + "/",))]
    web = [w for w in WEB if touched(EVERY_WEB) or touched((w + "/",))
           or w in ("console", "admin") and "server/docs/openapi.json" in paths]
    return {"go": json.dumps(go), "web": json.dumps(web), "app": "app" if touched(APP) else ""}


if __name__ == "__main__":
    for key, value in plan(sys.stdin.read().splitlines()).items():
        print(f"{key}={value}")
