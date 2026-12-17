#!/usr/bin/env python3
"""Result reuse: a CI job group whose inputs are unchanged since a commit where the whole group was green is not run again.

A group is the jobs that share one set of inputs (cli: cli-lint and the five cli shards). Its key is a hash of the commit's root tree
without the areas the group cannot read (Bazel's action key: the digests of the declared inputs; a Go test-cache key is the same idea).
Everything that is not a module directory (tools/, deploy/, .github/, .circleci/, go.work, .go-version, e2e/, ...) is an input of every
group, so a change there reruns everything; a change inside a module directory reruns the groups that can read that module (its go.mod
dependencies, EXTRA below) and no other. Green groups are recorded as the git ref refs/ci-green/<group>/<key> pointing at the commit
that was green: the one place CircleCI jobs and GitHub jobs both read with `git ls-remote`, independent of branches and history.

  tools/ci_reuse.py hit JOB                          # CircleCI job: exit 0 = its group has a green donor (the job halts), 1 = run it
  tools/ci_reuse.py github --repo R --sha S [--dispatch --shared true|false]   # test.yml: which GitHub job groups run (key=value lines)
  tools/ci_reuse.py record --repo R --sha S --run-id ID   # after the CI gate: record every group that is fully green on S
  tools/ci_reuse.py mark GROUP --sha S               # a workflow that ran a whole group itself (mobile.yml) records it green on S
A group's key leaves out the `*_test.go` files of the modules it does not run tests of (TESTS below): a test-only change reruns the groups
that run those tests, not the ones that only build or read the module's other files.
tools/test_ci_reuse.py checks the module table against go.mod, the paths the modules read and the jobs of .circleci/continue.yml.
"""
import argparse, datetime, hashlib, json, re, subprocess, sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_gate  # noqa: E402  (the CircleCI statuses of a commit)

REF = "refs/ci-green"
VERSION = "1"  # bump to drop every recorded result (a change of how a key is made)
TRACKERS = ("CHECKLIST.md", "PLAN.md", "WHITEBOARD.md")  # only TRACKER_READERS read the repository's own (tools/ci_changes.py skips them too)
TRACKER_READERS = ("policy", "smoke")  # smoke: test_browser_links.py asserts a CHECKLIST.md row
# Groups with a check that reads data outside the repository (advisories, licenses, doc links): their key changes every ISO week, so a new
# finding shows within a week even when no input changed.
WEEKLY = ("server", "policy")
GO = ("shared", "relay", "cli", "edge", "helper", "server")
AREAS = GO + ("console", "admin", "marketing", "mobile", "brand", "status")  # the directories only some groups read
# What a module reads besides its go.mod dependencies (derived below): an area (the drain machine is built from cli, the server tests run
# a built pbh, the console builds its WASM from cli) or one path of another area (the OpenAPI document, the helper's installer script).
EXTRA = {"cli": ("server/docs", "helper/deploy"), "edge": ("cli",), "server": ("helper",), "console": ("cli", "server/docs"),
         "admin": ("server/docs", "server/internal/httpapi/operator_handlers.go")}
# The areas (or one path inside an area) whose *_test.go files a group reads: it runs their `go test` (or builds a test binary, or scans them).
# A group not named here reads no test file; a module's tests are no input of a group that only builds or reads the module.
TESTS = {"shared": ("shared",), "cli": ("cli",), "relay": ("relay",), "helper": ("helper",), "server": ("server",),
         "edge": ("edge", "cli/cmd/browserterminal-wasm"),  # ci-job.sh edge_extras: the drain test binary is built in cli
         "e2e": ("server", "relay/selfhost"),  # TestE2ECore (server/internal/app) builds relay's selfhost test binary
         "e2e-multi": ("server",),  # tools/e2e/run.sh builds server/internal/app's test binary
         "policy": AREAS,  # check_domains.py scans every tracked file, test_ci_shards.py reads a server test
         "skip-audit": GO, "platform-shared": ("shared",), "platform-cli": ("cli",), "s4u": ("cli",), "macos-root": ("cli",),
         "mobile": ("cli",)}  # cli/mobile and cli/internal/splitdns tests
OSES = ("macos-latest", "windows-latest", "windows-11-arm")
PACKAGES = {"linux-amd64": "ubuntu-24.04", "linux-arm64": "ubuntu-24.04-arm", "windows-amd64": "windows-2025",
            "windows-arm64": "windows-11-arm", "darwin-arm64": "blacksmith-6vcpu-macos-26"}


def shards(name, count):
    return [f"{name}-shard-{n}" for n in range(1, count + 1)]


# group -> (areas it reads, the jobs that must all be green: CircleCI job names, GitHub job names)
GROUPS = {
    "shared": (("shared",), ["shared"]),
    "cli": (("cli",), ["cli-lint", *shards("cli", 5)]),
    "relay": (("relay",), ["relay"]),
    "edge": (("edge",), ["edge"]),
    "helper": (("helper",), ["helper"]),
    "server": (("server",), ["server-lint", *shards("server", 4)]),
    "console": (("console",), ["console"]),
    "admin": (("admin",), ["admin"]),
    "smoke": (("cli", "shared"), ["smoke"]),  # test_ssh_mac_rows.py reads cli/cmd/pb/ssh_command.go, test_winhost.py shared/policy/schema.json
    "policy": (AREAS, ["policy"]),  # reads the whole repository: domains, doc links, migration numbers
    "e2e": (("cli", "server", "edge", "relay", "helper", "shared"), shards("e2e", 5)),
    "e2e-multi": (("cli", "server", "edge", "relay", "helper", "shared"), ["e2e-multi"]),
    "skip-audit": (GO, ["skip-audit"]),
    "platform-shared": (("shared",), [f"shared on {os}" for os in OSES]),
    "platform-cli": (("cli",), [f"cli on {os}" for os in OSES]),
    "s4u": (("cli",), ["Windows logged-out S4U"]),
    "macos-root": (("cli",), ["cli root on macOS"]),
    "package": (("cli",), [f"package {target}" for target in PACKAGES]),
    # .github/workflows/mobile.yml (its own workflow on the feat/mobile-app branches: it records its group itself, `mark`); cli/mobile links shared/redact
    "mobile": (("mobile", "cli"), ["Flutter analyze and test", "Android APK", "Go core (cli/mobile) vet and tests", "Gateway pages fit a phone (tests and screenshots)"]),
}
JOB_GROUP = {job: group for group, (_, jobs) in GROUPS.items() for job in jobs}


def git(*args):
    return subprocess.run(["git", *args], capture_output=True, text=True, check=True, timeout=120).stdout


def module_deps(area, rev="HEAD"):
    """What `area` reads: the paperboat modules its go.mod names, plus EXTRA (areas and paths)."""
    deps = set(EXTRA.get(area, ()))
    if area in GO:
        gomod = git("show", f"{rev}:{area}/go.mod")
        deps |= {m for m in re.findall(r"github\.com/pinksaucepasta/paperboat/(\w+)", gomod) if m in GO}
    return deps


def expand(areas, rev="HEAD"):
    """(areas, paths) a group reads, transitively; a path inside a whole area read anyway is dropped."""
    seen, todo = set(), list(areas)
    while todo:
        area = todo.pop()
        if area not in seen:
            seen.add(area)
            todo.extend(module_deps(area, rev) if "/" not in area else ())
    return {a for a in seen if "/" not in a}, sorted(p for p in seen if "/" in p and p.split("/")[0] not in seen)


def without_tests(area, keep, rev):
    """The lines of a Go area's files without its *_test.go files, except the ones under a path in `keep`."""
    lines = []
    for entry in git("ls-tree", "-r", "-z", rev, "--", area).split("\0"):
        if entry:
            meta, name = entry.split("\t", 1)
            if not name.endswith("_test.go") or any(name.startswith(p + "/") for p in keep):
                mode, _, sha = meta.split()
                lines.append(f"{name} {mode} {sha}\n")  # the mode too: a tree hash covers it
    return lines


def key(group, rev="HEAD"):
    read, paths = expand(GROUPS[group][0], rev)
    tests = TESTS.get(group, ())
    lines = []
    for entry in git("ls-tree", "-z", rev).split("\0"):
        if not entry:
            continue
        meta, name = entry.split("\t", 1)
        if (name in TRACKERS and group not in TRACKER_READERS) or (name in AREAS and name not in read):
            continue
        if name in GO and name not in tests:  # this group runs none of the module's tests
            lines += without_tests(name, [p for p in tests if p.startswith(name + "/")], rev)
        else:
            lines.append(f"{name} {meta.split()[2]}\n")
    for path in paths:  # one path of an area the group does not otherwise read
        entry = git("ls-tree", rev, "--", path).split()
        lines.append(f"{path} {entry[2] if entry else 'missing'}\n")
    week = datetime.date.today().strftime("%G-W%V") if group in WEEKLY else ""
    return hashlib.sha256(f"ci-reuse-{VERSION} {group} {week}\n{''.join(lines)}".encode()).hexdigest()


def donor(group, rev="HEAD", run=git):
    """The commit that was green with this group's inputs, or None (also when the remote cannot be read: then the group runs)."""
    ref = f"{REF}/{group}/{key(group, rev)}"
    try:
        out = run("ls-remote", "origin", ref).split()
    except (OSError, subprocess.SubprocessError):
        return None
    return out[0] if out and out[1] == ref else None


def github_plan(rev, dispatch=False, shared=True, find=donor):
    """The outputs of test.yml's `changes` job: which GitHub job groups run (matrix JSON and flags) and which were reused.
    A dispatched run (a narrowed one, by hand) reuses nothing and has no package jobs; shared=false is a cli package shard."""
    def run(group):
        return dispatch or not find(group, rev)
    wanted = {"platform-shared": shared, "platform-cli": True, "s4u": shared, "macos-root": shared, "package": not dispatch}
    runs = {g for g, want in wanted.items() if want and run(g)}
    reused = [g for g in wanted if wanted[g] and g not in runs]
    modules = [m for m, g in (("shared", "platform-shared"), ("cli", "platform-cli")) if g in runs]
    packages = [{"target": t, "runs_on": on} for t, on in PACKAGES.items()] if "package" in runs else []
    return {"platform": json.dumps({"include": [{"os": os, "module": m} for m in modules for os in OSES]}),
            "package": json.dumps({"include": packages}), "run_platform": str(bool(modules)).lower(),
            "run_s4u": str("s4u" in runs).lower(), "run_macos_root": str("macos-root" in runs).lower(),
            "run_package": str(bool(packages)).lower(), "reused": ",".join(reused)}


def green_groups(states):
    """Groups whose jobs all succeeded; states = {job name: 'success' | other}."""
    return [g for g, (_, jobs) in GROUPS.items() if all(states.get(j) == "success" for j in jobs)]


def record(repo, sha, run_id, fetch=ci_gate.gh, run=git):
    states = {name.removeprefix(ci_gate.PREFIX + ": "): v for name, v in ci_gate.circle_jobs(repo, sha, fetch).items()}
    for page in ci_gate.pages(fetch(f"repos/{repo}/actions/runs/{run_id}/jobs?per_page=100")):
        states.update({j["name"]: j.get("conclusion") for j in page.get("jobs", [])})
    recorded = []
    for group in green_groups(states):
        if donor(group, sha, run):
            continue
        try:  # one group's failed push does not keep the others from being recorded
            run("push", "origin", f"{sha}:{REF}/{group}/{key(group, sha)}")
            recorded.append(group)
        except subprocess.SubprocessError as error:
            print(f"ci reuse: could not record {group}: {error}", file=sys.stderr)
    return recorded


def mark(group, sha, run=git):
    """Record `group` as green on `sha`, for a workflow that ran every job of the group itself (the CI job of test.yml sees only its own)."""
    if donor(group, sha, run):
        return False
    run("push", "origin", f"{sha}:{REF}/{group}/{key(group, sha)}")
    return True


def main(argv=None):
    parser = argparse.ArgumentParser()
    modes = parser.add_subparsers(dest="mode", required=True)
    modes.add_parser("hit").add_argument("job")
    for name in ("github", "record"):
        sub = modes.add_parser(name)
        sub.add_argument("--repo", required=True)
        sub.add_argument("--sha", required=True)
    modes.choices["github"].add_argument("--dispatch", action="store_true")
    modes.choices["github"].add_argument("--shared", default="true")
    modes.choices["record"].add_argument("--run-id", required=True)
    sub = modes.add_parser("mark")
    sub.add_argument("group", choices=sorted(GROUPS))
    sub.add_argument("--sha", required=True)
    args = parser.parse_args(argv)
    try:
        if args.mode == "hit":
            group = JOB_GROUP.get(args.job)
            found = donor(group) if group else None
            print(f"ci reuse: {args.job}: " + (f"group {group} was green at {found} with these inputs" if found else "no green result for these inputs, running"),
                  file=sys.stderr)
            return 0 if found else 1
        if args.mode == "github":
            plan = github_plan(args.sha, args.dispatch, args.shared == "true")
            print("\n".join(f"{k}={v}" for k, v in plan.items()))
            print(f"ci reuse: reused groups: {plan['reused'] or 'none'}", file=sys.stderr)
            return 0
        if args.mode == "mark":
            print(f"ci reuse: {args.group} " + ("recorded" if mark(args.group, args.sha) else "already recorded"), file=sys.stderr)
            return 0
        print(f"ci reuse: recorded {record(args.repo, args.sha, args.run_id) or 'nothing new'}", file=sys.stderr)
    except (OSError, ValueError, subprocess.SubprocessError) as error:  # a plan that cannot be made runs everything; a record that fails records nothing
        print(f"ci reuse: {error}", file=sys.stderr)
        if args.mode == "github":
            print("\n".join(f"{k}={v}" for k, v in github_plan(args.sha, args.dispatch, args.shared == "true", find=lambda *_: None).items()))
        return 0 if args.mode == "github" else 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
