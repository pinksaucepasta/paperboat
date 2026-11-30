#!/usr/bin/env python3
"""A server, edge, relay or pbh image is built and deployed only from a commit on origin/main, so the revision an
image or binary names (label org.opencontainers.image.revision, --version) is always source anyone can read.

usage: main_commit.py check <commit>      prints the full sha; exit 1 when it is not on origin/main
       main_commit.py archive <commit>    the same check, then the image's build context as a tar on stdout
"""
import re
import subprocess
import sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
# Every image builds from the repository root of its commit, without these trees (README 'Building and deploying images').
CONTEXT = (".", ":!console", ":!marketing", ":!tools")
# The full ref: a local branch or tag called origin/main would win over the short name.
MAIN = "refs/remotes/origin/main"


class NotOnMain(Exception):
    pass


def _git(repo, *args):
    try:
        return subprocess.run(["git", *args], capture_output=True, cwd=repo, timeout=300)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise NotOnMain(f"git {args[0]} did not run ({error}), so the commit cannot be checked") from None


def warn(message):
    print(message, file=sys.stderr, flush=True)


def require(commit, repo=REPO):
    """`commit` (40 hex) when origin/main, fetched now, holds it. Raises NotOnMain otherwise. When the fetch fails (origin
    unreachable) the clone's last fetched origin/main decides, with a loud warning: it only ever held pushed main commits."""
    if not re.fullmatch(r"[0-9a-f]{40}", commit or ""):
        raise NotOnMain(f"{commit or 'an unknown commit'} is not a full 40-hex commit, so it is not on origin/main")
    fetched = _git(repo, "fetch", "-q", "origin", f"+refs/heads/main:{MAIN}").returncode == 0
    if not fetched:
        if _git(repo, "rev-parse", "--verify", "-q", MAIN).returncode:
            raise NotOnMain(f"git fetch origin main failed and this clone has no {MAIN}, so {commit[:12]} cannot be shown to be on origin/main")
        warn(f"WARNING: git fetch origin main failed; checking {commit[:12]} against this clone's last fetched {MAIN} instead")
    if _git(repo, "merge-base", "--is-ancestor", commit, MAIN).returncode:
        raise NotOnMain(f"{commit[:12]} is not on origin/main{'' if fetched else ' (as last fetched: the fetch failed)'} "
                        "(push it there first; a shallow clone needs its full history)")
    return commit


def resolve(name, repo=REPO):
    """The full sha of the commit `name` names in this clone."""
    done = _git(repo, "rev-parse", "--verify", "-q", "--end-of-options", name + "^{commit}")
    if done.returncode:
        raise NotOnMain(f"{name} is not a commit in this clone, so it is not on origin/main")
    return done.stdout.decode().strip()


def main(argv):
    if len(argv) != 2 or argv[0] not in ("check", "archive"):
        print(__doc__, file=sys.stderr)
        return 64
    try:
        full = require(resolve(argv[1]))
    except NotOnMain as error:
        print(f"refused: {error}", file=sys.stderr)
        return 1
    if argv[0] == "check":
        print(full)
        return 0
    return subprocess.run(["git", "archive", full, "--", *CONTEXT], cwd=REPO).returncode


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
