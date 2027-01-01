#!/usr/bin/env python3
"""Which checks a pull request needs (.github/workflows/pr.yml): reads changed paths on stdin, prints outputs for $GITHUB_OUTPUT."""
import json, pathlib, sys

GO = ("cli", "server", "shared", "relay", "edge", "helper")
WEB = ("console", "admin", "marketing", "status")
# A change here can break every module, or the checks themselves.
EVERY_GO = ("shared/", "tools/", ".github/", "go.work", ".go-version")
EVERY_WEB = ("packages/", "brand/", "tools/", ".github/", "package.json", "bun.lock", "turbo.json")
APP = ("app/", "mobile/", "cli/mobile/", "shared/", ".github/actions/android-apk/")


def plan(paths, root=pathlib.Path(".")):
    def touched(prefixes):
        return any(p.startswith(prefixes) for p in paths)

    go = [m for m in GO if touched(EVERY_GO) or touched((m + "/",))]
    web = [w for w in WEB if touched(EVERY_WEB) or touched((w + "/",))
           or w in ("console", "admin") and "server/docs/openapi.json" in paths]
    app = next((d for d in ("app", "mobile") if (root / d / "pubspec.yaml").is_file()), "")
    return {"go": json.dumps(go), "web": json.dumps(web), "app": app if touched(APP) else ""}


if __name__ == "__main__":
    for key, value in plan(sys.stdin.read().splitlines()).items():
        print(f"{key}={value}")
