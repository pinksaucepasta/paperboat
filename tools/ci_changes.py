#!/usr/bin/env python3
"""Which commits may skip the code tests: a commit that changes only paths no test builds or runs (marketing/, WHITEBOARD.md), on top of
code CI already has a run for. Such a commit runs no Go, e2e, console, macOS or Windows job; the checks that read those paths (the `policy`
job: domains and doc links) still run, and its CI check takes over the verdict of that earlier run (tools/ci_gate.py --inherit), so it is
never greener than the code under it. Anything unknown (no earlier run, a git or API error) means the full suite.

  tools/ci_changes.py circle LAST_HEAD_FILE      # .circleci/config.yml: prints true (skip) or false; the file holds the previous pipeline's commit
  tools/ci_changes.py github --repo OWNER/NAME --sha SHA   # test.yml: prints skip=true|false and anchor=SHA for $GITHUB_OUTPUT
"""
import argparse, json, subprocess, sys

SKIP_DIRS = ("marketing/",)
SKIP_FILES = ("WHITEBOARD.md",)
DEPTH = 200  # commits walked back at most


def git(*args):
    return subprocess.run(["git", *args], capture_output=True, text=True, check=True, timeout=120).stdout


def skippable(paths):
    return all(p in SKIP_FILES or p.startswith(SKIP_DIRS) for p in paths)


def changed(base, head, run=git):
    # --no-renames: a file moved from code into marketing/ lists both paths
    return [p for p in run("diff", "--no-renames", "--name-only", "-z", base, head).split("\0") if p]


def anchor(head, tested, run=git):
    """The oldest ancestor of head that CI has a run for (tested(sha)) and whose code is head's, or None: run the full suite.
    The oldest is the run that tested the code; later ones skipped and point back to it."""
    history = run("rev-list", "--first-parent", f"--max-count={DEPTH}", head).split()
    if len(history) < 2:
        return None
    own = changed(history[1], history[0], run)
    if not own or not skippable(own):  # an empty commit is a request to run CI again
        return None
    same_code = []
    for sha in history[1:]:
        if not skippable(changed(sha, history[0], run)):
            break
        same_code.append(sha)
    return next((sha for sha in reversed(same_code) if tested(sha)), None)


def has_push_run(repo, sha):
    out = subprocess.run(["gh", "api", f"repos/{repo}/actions/workflows/test.yml/runs?head_sha={sha}&event=push&per_page=1"],
                         capture_output=True, text=True, check=True, timeout=60).stdout
    return json.loads(out)["total_count"] > 0


def main(argv=None):
    parser = argparse.ArgumentParser()
    modes = parser.add_subparsers(dest="mode", required=True)
    modes.add_parser("circle").add_argument("last_head_file")
    hub = modes.add_parser("github")
    hub.add_argument("--repo", required=True)
    hub.add_argument("--sha", required=True)
    args = parser.parse_args(argv)
    found = None
    try:
        if args.mode == "circle":
            with open(args.last_head_file) as f:
                last = f.read().strip()
            found = anchor("HEAD", lambda sha: sha == last)
        else:
            found = anchor(args.sha, lambda sha: has_push_run(args.repo, sha))
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as error:
        print(f"ci changes: {error}", file=sys.stderr)
    print(f"ci changes: {'only skippable paths since ' + found if found else 'full suite'}", file=sys.stderr)
    if args.mode == "circle":
        print("true" if found else "false")
    else:
        print(f"skip={'true' if found else 'false'}\nanchor={found or ''}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
