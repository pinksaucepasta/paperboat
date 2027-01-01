#!/usr/bin/env python3
"""Result reuse: a CI job group whose inputs are unchanged since a commit where the whole group was green is not run again.

A group is the jobs that share one set of inputs (cli: cli-lint, cli-extras and the five cli shards). Its key is a hash of the commit's root tree
without the areas the group cannot read (Bazel's action key: the digests of the declared inputs; a Go test-cache key is the same idea).
Everything that is not a module directory (tools/, deploy/, .github/, .circleci/, go.work, .go-version, e2e/, ...) is an input of every
group, so a change there reruns everything; a change inside a module directory reruns the groups that can read that module (its go.mod
dependencies, EXTRA below) and no other. Green groups are recorded as the git ref refs/ci-green/<group>/<key> pointing at the commit
that was green: the one place CircleCI jobs and GitHub jobs both read with `git ls-remote`, independent of branches and history.

  tools/ci_reuse.py plan --sha S [GROUP...]          # the keys of every group (or the named ones) as `group=key,...`: computed once per commit
  tools/ci_reuse.py hit JOB                          # CircleCI job (keys in $REUSE_KEYS): exit 0 = its group has a green donor (halt), 1 = run it
  tools/ci_reuse.py github --repo R --sha S [--dispatch --no-keys --shared true|false]   # test.yml: which GitHub job groups run (key=value lines)
  tools/ci_reuse.py record --repo R --sha S --run-id ID   # after the CI gate (keys in $REUSE_KEYS): record every group that is fully green on S
  tools/ci_reuse.py mark GROUP --sha S               # a workflow that ran a whole group itself (mobile.yml, key in $REUSE_KEYS) records it green on S
The keys (a go list per build, so Go) are computed once per commit by the job that plans the run (CircleCI `setup`, `changes` of test.yml and
mobile.yml) and handed to the jobs; a job without them (missing or malformed) runs, and a record without them records nothing.
A group that only builds binaries from a module is keyed by the Go source its builds compile (PACKAGE_KEYS: `go list -deps`), not by the module;
when the listing fails the group is keyed by module. A group's key leaves out the `*_test.go` files of the modules it does not run tests of (TESTS below): a test-only change reruns the groups
that run those tests, not the ones that only build or read the module's other files.
tools/test_ci_reuse.py checks the module table against go.mod, the paths the modules read and the jobs of .circleci/continue.yml.
"""
import argparse, atexit, collections, datetime, functools, hashlib, json, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_gate  # noqa: E402  (the CircleCI statuses of a commit)
import ci_second_account  # noqa: E402  (the jobs of a run GitHub had no machine for)

REF = "refs/ci-green"
VERSION = "1"  # bump to drop every recorded result (a change of how a key is made)
TRACKERS = ("CHECKLIST.md", "PLAN.md", "WHITEBOARD.md")  # only TRACKER_READERS read the repository's own (tools/ci_changes.py skips them too)
TRACKER_READERS = ("policy", "smoke")  # smoke: test_browser_links.py asserts a CHECKLIST.md row
# Groups with a check that reads data outside the repository (advisories, licenses, doc links): their key changes every ISO week, so a new
# finding shows within a week even when no input changed.
WEEKLY = ("server", "policy")
GO = ("shared", "relay", "cli", "edge", "helper", "server")
WEB = ("console", "admin", "packages", "marketing", "brand", "status")  # the Bun workspace of the root package.json
AREAS = GO + WEB + ("mobile",)  # the directories only some groups read
WEB_ROOT = ("package.json", "bun.lock", "turbo.json")  # the workspace's own files: read by the groups that read one of WEB
# What a module reads besides its go.mod dependencies (derived below): an area (the drain machine is built from cli, the server tests run
# a built pbh, the console builds its WASM from cli) or one path of another area (the OpenAPI document, the helper's installer script).
EXTRA = {"cli": ("server/docs", "helper/deploy", "mobile/lib/core/channel_core.dart", "mobile/android/app/src/main/kotlin"), "edge": ("cli",), "server": ("helper",), "console": ("cli", "server/docs", "packages",
         "mobile/android/app/src/main/assets/fonts/JetBrainsMono-Regular.ttf"),
         "admin": ("packages", "server/docs", "server/internal/httpapi/operator_handlers.go", "server/internal/operatoractions", "console/scripts/text-centering.mjs",
                   "console/scripts/passkeys-stub.mjs")}
# The areas (or one path inside an area) whose *_test.go files a group reads: it runs their `go test` (or builds a test binary, or scans them).
# A group not named here reads no test file; a module's tests are no input of a group that only builds or reads the module.
TESTS = {"shared": ("shared",), "cli": ("cli",), "relay": ("relay",), "helper": ("helper",), "server": ("server",),
         "edge": ("edge", "cli/internal/browserterminal"),  # ci-job.sh edge_extras: the drain test binary is built in cli
         "e2e": ("server", "relay/selfhost"),  # TestE2ECore (server/ee/e2e) builds relay's selfhost test binary
         "e2e-multi": ("server",),  # tools/e2e/run.sh builds server/ee/e2e's test binary
         "policy": AREAS,  # check_domains.py scans every tracked file, test_ci_shards.py reads a server test
         "skip-audit": GO, "platform-shared": ("shared",), "platform-cli": ("cli",), "s4u": ("cli",), "macos-root": ("cli",),
         "mobile": ("cli",)}  # cli/mobile and cli/internal/splitdns tests

OSES = ("macos-26", "windows-latest", "windows-11-arm")
PACKAGES = {"linux-amd64": "ubuntu-24.04", "linux-arm64": "ubuntu-24.04-arm", "windows-amd64": "windows-2025",
            "windows-arm64": "windows-11-arm", "darwin-arm64": "macos-26"}

# Groups that run no `go test` of a module and only build binaries from it (or read one file of it) are keyed by the Go source the jobs
# compile, not by the module: a *.go file of a Go area that no build below compiles is no input of the group (like Go's build cache key and
# Bazel's action key, the closure of `go list -deps`). Every other file of the area (scripts, embed files, go.mod, go.sum, fixtures, docs)
# stays an input. A Build is one `go list -deps` for what a job builds (test=True: tests, with the root packages' test files) in a module
# directory, for each target and tag set; the IgnoredGoFiles of a listed package count too, so a file another target compiles is in the key.
Build = collections.namedtuple("Build", "dir packages targets tags test cgo", defaults=(("",), False, "0"))
AMD64, LINUX = (("linux", "amd64"),), (("linux", "amd64"), ("linux", "arm64"))
ALL_PB = tuple(tuple(target.split("-")) for target in PACKAGES)  # the release packages: linux, windows, darwin
PB = Build("cli", ("./cmd/pb",), LINUX)
E2E_TAGS = ("", "e2etest,pbe2efault")  # the seams the e2e's builds add
WASM = (("js", "wasm"),)
# group -> (builds, .go files read by path, areas keyed by package: None = every Go area the group reads and does not run the tests of)
PACKAGE_KEYS = {
    # server/ee/e2e/e2e_core_test.go:417, e2e_update_from_test.go:65 and e2e_update_p3_test.go:169,218 build cli's pb and tools,
    # e2e_core_edge_test.go:57-59 the edge and relay binaries and relay's selfhost test binary; the test run itself is server/ee/e2e
    "e2e": ((Build("cli", ("./cmd/pb", "./tools/tuf-repository", "./tools/release-plan"), LINUX, E2E_TAGS),
             Build("edge", ("./cmd/paperboat-edge",), AMD64), Build("relay", ("./cmd/paperboat-relay",), AMD64),
             Build("relay", ("./selfhost",), AMD64, test=True, cgo="1"), Build("server", ("./ee/e2e",), AMD64, ("", "coreedition"), test=True, cgo="1")), (), None),
    # tools/e2e/run.sh:51 builds pb, :54 the server's test binary
    "e2e-multi": ((PB._replace(targets=AMD64), Build("server", ("./ee/e2e",), AMD64, test=True, cgo="1")), (), None),
    # test_ssh_mac_rows.py reads these; the other smoke tests read no Go file
    "smoke": ((), ("cli/cmd/pb/ssh_command.go", "cli/internal/hostruntime/service/service.go", "cli/internal/hostruntime/hostinstall/tray_darwin.go"), None),
    # cli/tools/package-smoke.sh and .ps1 build pb for the release targets (build-release-asset.sh mkwinres for the Windows resources)
    "package": ((Build("cli", ("./cmd/pb",), ALL_PB), Build("cli", ("./tools/mkwinres",), (("linux", "amd64"), ("windows", "amd64")))), (), None),
    # tools/ci-job.sh edge_extras: the drain machine's test binary is built in cli
    "edge": ((Build("cli", ("./internal/browserterminal",), AMD64, test=True, cgo="1"),), (), ("cli",)),
    # console/scripts/build-terminal-wasm.sh and build-environment-vault-wasm.sh
    # and console/scripts/check-shared-page.mjs, which screenshots the page tunnelmanager's test writes
    "console": ((Build("cli", ("./cmd/browserterminal-wasm", "./cmd/environmentvault-wasm"), WASM),
                 Build("cli", ("./internal/hostruntime/tunnelmanager",), AMD64, test=True, cgo="1")),
                # Go files console/lib/*.test.ts read: inspector/channel, services, mcp-agents, device-type, policy
                ("cli/internal/hostruntime/inspectorapi/service.go", "cli/internal/inspector/capture.go", "cli/internal/inspector/replay.go",
                 "cli/internal/inspector/replay_edit.go", "cli/cmd/pb/service_target.go", "shared/machineservices/services.go",
                 "cli/internal/agentskill/agentskill.go", "shared/mcpcatalog/links.go", "shared/mcpcatalog/machines.go",
                 "shared/mcpcatalog/network.go", "shared/mcpcatalog/workspace.go", "shared/devicetype/devicetype.go", "shared/policy/policy.go"), None),
    # tools/test-web-images.sh: the console image builds its WASM, the core image the server
    "core-web": ((Build("cli", ("./cmd/browserterminal-wasm", "./cmd/environmentvault-wasm"), WASM),
                  Build("server", ("./cmd/paperboat-server",), AMD64)), (), None),
    # mobile.yml: the Go core's vet and tests (go: ./mobile; pages: ./internal/splitdns) and gomobile bind (mobile/tool/build-core.sh)
    "mobile": ((Build("cli", ("./mobile", "./internal/splitdns"), AMD64, test=True, cgo="1"),
                Build("cli", ("./mobile",), (("android", "arm64"), ("android", "amd64")), cgo="1")), (), GO),
}

# Data files whose only readers are one package's go:embed (and tools/error-words.py, which writes them): file -> that package's directory.
# A group keyed by package reads one only when a build compiles the package; every program links shared/redact, so the groups that run a
# module's tests (keyed by module) still read it, and so do the binary groups that build a program (the word list is in the binary).
EMBEDDED = {"shared/redact/errorwords.txt": "shared/redact", "shared/redact/gopackages.txt": "shared/redact"}


def shards(name, count):
    return [f"{name}-shard-{n}" for n in range(1, count + 1)]


# A group that proves one part against programs of others: its whole input, with the packages that part is built from.
ONLY = {"scim": ("server/ee/teamidentity", "server/internal", "shared", "server/go.mod", "tools/ci-job.sh")}

# group -> (areas it reads, the jobs that must all be green: CircleCI job names, GitHub job names)
GROUPS = {
    "shared": (("shared",), ["shared"]),
    "cli": (("cli",), ["cli-lint", "cli-extras", *shards("cli", 5)]),
    "relay": (("relay",), ["relay"]),
    "edge": (("edge",), ["edge"]),
    "helper": (("helper",), shards("helper", 5)),
    "server": (("server",), ["server-lint", *shards("server", 4)]),
    "scim": ((), ["scim"]),  # ONLY
    "console": (("console",), shards("console", 4)),
    "admin": (("admin",), ["admin"]),
    "core-web": (("server", "shared", "console", "admin"), ["core-web"]),
    "smoke": (("cli", "shared"), ["smoke"]),  # test_ssh_mac_rows.py reads cli/cmd/pb/ssh_command.go, test_winhost.py shared/policy/schema.json
    "policy": (AREAS, ["policy"]),  # reads the whole repository: domains, doc links, migration numbers
    "e2e": (("cli", "server", "edge", "relay", "helper", "shared"), [*shards("e2e", 5), "e2e-services", "e2e-team-services", "e2e-private-udp", "e2e-scoped-token", "e2e-console-tunnel", "e2e-edge-moves", "e2e-shared-node", "e2e-core-edition", "e2e-app-core", "e2e-update-streams", "e2e-update-idle-streams", "e2e-update-access", "e2e-relay-restart", "e2e-bad-network", "e2e-device-tunnel"]),
    "e2e-multi": (("cli", "server", "edge", "relay", "helper", "shared"), ["e2e-multi"]),
    "skip-audit": (GO, ["skip-audit"]),
    "platform-shared": (("shared",), [f"shared on {os}" for os in OSES]),
    "platform-cli": (("cli",), [f"cli on {os}" for os in OSES]),
    "s4u": (("cli",), ["Windows logged-out S4U"]),
    "macos-root": (("cli",), ["cli root on macOS"]),
    "package": (("cli",), [f"package {target}" for target in PACKAGES]),
    # .github/workflows/mobile.yml (its own workflow on the feat/mobile-app branches: it records its group itself, `mark`); cli/mobile links shared/redact
    "mobile": (("mobile", "cli", "console"), ["Flutter analyze and test", "Android APK", "Go core (cli/mobile) vet and tests", "Gateway pages fit a phone (tests and screenshots)", "Console device icons (browser check and screenshots)"]),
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


@functools.lru_cache(maxsize=None)
def go_bin():
    """The directory of exactly .go-version's Go (tools/go-ensure.sh), or None."""
    try:
        done = subprocess.run([str(Path(__file__).resolve().parent / "go-ensure.sh")], capture_output=True, text=True, timeout=600)
    except (OSError, subprocess.SubprocessError):
        return None
    return done.stdout.strip() if done.returncode == 0 and done.stdout.strip() else None


@functools.lru_cache(maxsize=None)
def checkout(rev):
    """The Go modules of `rev` unpacked in a scratch directory (go list reads files), for the life of this process."""
    root = tempfile.mkdtemp(prefix="ci-reuse-")
    atexit.register(shutil.rmtree, root, ignore_errors=True)
    present = git("ls-tree", "--name-only", rev).split()
    names = [n for n in ("go.work", "go.work.sum", *GO) if n in present]
    archive = subprocess.run(["git", "archive", rev, "--", *names], capture_output=True, timeout=300, check=True).stdout
    subprocess.run(["tar", "-x", "-C", root], input=archive, check=True, timeout=300)
    return root


def go_list(root, build, goos, goarch, tags):
    """The .go files (paths relative to the repository) `go list -deps` of a Build compiles. Raises when the listing is not trustworthy."""
    gobin = go_bin()
    if gobin is None:
        raise OSError("no go")
    env = {**os.environ, "PATH": f"{gobin}:{os.environ['PATH']}", "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOPROXY": "off", "GOOS": goos, "GOARCH": goarch,
           "CGO_ENABLED": build.cgo}
    fields = "ImportPath,Dir,Standard,DepOnly,GoFiles,CgoFiles,IgnoredGoFiles,TestGoFiles,XTestGoFiles,Error"
    args = ["go", "list", "-e", "-deps", f"-json={fields}", *(["-test"] if build.test else []), *(["-tags", tags] if tags else []), *build.packages]
    out = subprocess.run(args, cwd=Path(root, build.dir), env=env, capture_output=True, text=True, timeout=300)
    if out.returncode:
        raise ValueError(f"go list {' '.join(build.packages)} in {build.dir}: {out.stderr.strip()[-300:]}")
    files, decoder, text, at, roots = set(), json.JSONDecoder(), out.stdout, 0, 0
    while True:
        at = len(text) - len(text[at:].lstrip())
        if at >= len(text):
            break
        package, at = decoder.raw_decode(text, at)
        if package.get("Standard") or not package.get("Dir", "").startswith(root + os.sep):
            continue  # the standard library and third-party modules are pinned by go.mod and go.sum
        if package.get("Error"):  # a package of this repository that does not load: its imports are unknown
            raise ValueError(f"{package['ImportPath']}: {package['Error'].get('Err')}")
        names = package.get("GoFiles", []) + package.get("CgoFiles", []) + package.get("IgnoredGoFiles", [])
        if build.test and not package.get("DepOnly"):
            names += package.get("TestGoFiles", []) + package.get("XTestGoFiles", [])
        roots += not package.get("DepOnly")
        directory = os.path.relpath(package["Dir"], root)
        files |= {f"{directory}/{n}" for n in names if build.test and not package.get("DepOnly") or not n.endswith("_test.go")}
    if not roots:
        raise ValueError(f"go list {' '.join(build.packages)} in {build.dir}: no package")
    return files


@functools.lru_cache(maxsize=None)
def compiled(group, rev):
    """The .go files the builds of `group` compile at `rev`, or None (fail closed: the group is then keyed by module)."""
    builds, files, _ = PACKAGE_KEYS[group]
    try:
        root = checkout(rev) if builds else None
        found = set(files)
        for build in builds:
            for goos, goarch in build.targets:
                for tags in build.tags:
                    found |= go_list(root, build, goos, goarch, tags)
        return found
    except (OSError, ValueError, subprocess.SubprocessError) as error:
        print(f"ci reuse: {group}: keyed by module, not by package: {error}", file=sys.stderr)
        return None


def package_lines(area, found, rev):
    """The lines of an area for a group keyed by package: every file but the *.go files that no build compiles and the embedded data
    files of a package that no build compiles."""
    lines = []
    for entry in git("ls-tree", "-r", "-z", rev, "--", area).split("\0"):
        if entry:
            meta, name = entry.split("\t", 1)
            if name in EMBEDDED and not any(f.startswith(EMBEDDED[name] + "/") for f in found):
                continue
            if not name.endswith(".go") or name in found:
                mode, _, sha = meta.split()
                lines.append(f"{name} {mode} {sha}\n")
    return lines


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
    if group in ONLY:
        lines = git("ls-tree", rev, "--", *ONLY[group])
        return hashlib.sha256(f"ci-reuse-{VERSION} {group}\n{lines}".encode()).hexdigest()
    read, paths = expand(GROUPS[group][0], rev)
    tests = TESTS.get(group, ())
    by_package = PACKAGE_KEYS.get(group)
    found = compiled(group, git("rev-parse", "--verify", f"{rev}^{{commit}}").strip()) if by_package else None  # the sha: "HEAD" moves
    lines = []
    for entry in git("ls-tree", "-z", rev).split("\0"):
        if not entry:
            continue
        meta, name = entry.split("\t", 1)
        if (name in TRACKERS and group not in TRACKER_READERS) or (name in AREAS and name not in read) or (name in WEB_ROOT and not read & set(WEB)):
            continue
        if found is not None and name in (by_package[2] or [a for a in GO if a not in tests]):  # binary-only: the Go source the builds compile
            lines += package_lines(name, found, rev)
        elif name in GO and name not in tests:  # this group runs none of the module's tests
            lines += without_tests(name, [p for p in tests if p.startswith(name + "/")], rev)
        else:
            lines.append(f"{name} {meta.split()[2]}\n")
    for path in paths:  # one path of an area the group does not otherwise read
        entry = git("ls-tree", rev, "--", path).split()
        lines.append(f"{path} {entry[2] if entry else 'missing'}\n")
    week = datetime.date.today().strftime("%G-W%V") if group in WEEKLY else ""
    return hashlib.sha256(f"ci-reuse-{VERSION} {group} {week}\n{''.join(lines)}".encode()).hexdigest()


def plan_keys(rev, groups=None):
    """{group: key} at `rev`, for all groups or the named ones."""
    return {group: key(group, rev) for group in (groups or GROUPS)}


def encode(keys):
    return ",".join(f"{group}={value}" for group, value in keys.items())


def decode(text):
    """The keys of `group=key,...`; an entry that is not a known group and a sha256 is dropped (that group then runs)."""
    pairs = (item.split("=", 1) for item in (text or "").split(",") if "=" in item)
    return {group: value for group, value in pairs if group in GROUPS and re.fullmatch(r"[0-9a-f]{64}", value)}


def donor(group, key, run=None):
    """The commit that was green with this group's inputs, or None (also when the remote cannot be read: then the group runs)."""
    ref = f"{REF}/{group}/{key}"
    try:
        out = (run or git)("ls-remote", "origin", ref).split()
    except (OSError, subprocess.SubprocessError):
        return None
    return out[0] if out and out[1] == ref else None


def github_plan(keys, dispatch=False, shared=True, find=donor):
    """The outputs of test.yml's `changes` job: which GitHub job groups run (matrix JSON and flags) and which were reused.
    A dispatched run (a narrowed one, by hand) reuses nothing and has no package jobs; shared=false is a cli package shard."""
    def run(group):  # a group without a key (the plan could not make it) runs
        return dispatch or group not in keys or not find(group, keys[group])
    wanted = {"platform-shared": shared, "platform-cli": True, "s4u": shared, "macos-root": shared, "package": not dispatch}
    runs = {g for g, want in wanted.items() if want and run(g)}
    reused = [g for g in wanted if wanted[g] and g not in runs]
    modules = [m for m, g in (("shared", "platform-shared"), ("cli", "platform-cli")) if g in runs]
    packages = [{"target": t, "runs_on": on} for t, on in PACKAGES.items()] if "package" in runs else []
    return {"platform": json.dumps({"include": [{"os": os, "module": m} for m in modules for os in OSES]}),
            "package": json.dumps({"include": packages}), "run_platform": str(bool(modules)).lower(),
            "run_s4u": str("s4u" in runs).lower(), "run_macos_root": str("macos-root" in runs).lower(),
            "run_package": str(bool(packages)).lower(), "second": "[]", "run_second": "false",
            "reused": ",".join(reused), "keys": encode(keys)}


def green_groups(states):
    """Groups whose jobs all succeeded; states = {job name: 'success' | other}."""
    return [g for g, (_, jobs) in GROUPS.items() if all(states.get(j) == "success" for j in jobs)]


def record(repo, sha, run_id, keys, fetch=ci_gate.gh, run=git, second_jobs=(), run_attempt=None, inputs=None):
    """Record the groups that are fully green on `sha` under the keys the jobs looked up (a group without a key is not recorded)."""
    states = {name.removeprefix(ci_gate.PREFIX + ": "): v for name, v in ci_gate.circle_jobs(repo, sha, fetch).items()}
    jobs = ci_second_account.run_jobs(repo, run_id, fetch)
    states.update({j["name"]: j.get("conclusion") for j in jobs})
    states.update(ci_second_account.passed(repo, sha, jobs, fetch, planned=second_jobs, run_id=run_id, run_attempt=run_attempt, inputs=inputs))
    recorded, failed = [], []
    for group in green_groups(states):
        if group not in keys or donor(group, keys[group], run):
            continue
        try:  # one group's failed push does not keep the others from being recorded
            run("push", "origin", f"{sha}:{REF}/{group}/{keys[group]}")
            recorded.append(group)
        except subprocess.SubprocessError as error:
            failed.append(group)
            print(f"::warning::ci reuse: could not record {group}: {error}")
    for group, (_, jobs) in GROUPS.items():  # why a group is not recorded, in the log (a silent miss costs a whole rerun)
        if group not in green_groups(states) and any(j in states for j in jobs):
            print(f"ci reuse: {group} not recorded, not green: " + ", ".join(f"{j}={states.get(j, 'missing')}" for j in jobs if states.get(j) != "success")[:300])
    return recorded, failed


def mark(group, sha, key, run=git):
    """Record `group` as green on `sha`, for a workflow that ran every job of the group itself (the CI job of test.yml sees only its own)."""
    if donor(group, key, run):
        return False
    run("push", "origin", f"{sha}:{REF}/{group}/{key}")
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
    modes.choices["github"].add_argument("--no-keys", action="store_true")  # a narrowed run is no verdict: no key, no Go
    modes.choices["github"].add_argument("--shared", default="true")
    modes.choices["record"].add_argument("--run-id", required=True)
    for name in ("plan", "mark"):
        modes.add_parser(name).add_argument("--sha", required=True)
    modes.choices["plan"].add_argument("groups", nargs="*")  # no choices: the old Python of CircleCI's setup image (3.8) refuses an empty list then
    modes.choices["mark"].add_argument("group", choices=sorted(GROUPS))
    args = parser.parse_args(argv)
    keys = decode(os.environ.get("REUSE_KEYS"))  # handed over by the job that planned the run
    try:
        if args.mode == "plan":
            print(encode(plan_keys(args.sha, args.groups)))
            return 0
        if args.mode == "hit":
            group = JOB_GROUP.get(args.job)
            found = donor(group, keys[group]) if group in keys else None
            print(f"ci reuse: {args.job}: " + (f"group {group} was green at {found} with these inputs" if found else "no green result for these inputs, running"),
                  file=sys.stderr)
            return 0 if found else 1
        if args.mode == "github":
            keys = {} if args.no_keys else plan_keys(args.sha)  # a dispatched run reuses nothing but a full one is recorded
            plan = github_plan(keys, args.dispatch, args.shared == "true")
            if os.environ.get("SKIP") != "true" and os.environ.get("GH_TOKEN"):
                inputs = json.loads(os.environ.get("INPUTS_JSON") or "{}") or None
                plan = ci_second_account.split_plan(plan, args.repo, args.sha, inputs=inputs)
            print("\n".join(f"{k}={v}" for k, v in plan.items()))
            print(f"ci reuse: reused groups: {plan['reused'] or 'none'}", file=sys.stderr)
            return 0
        if args.mode == "mark":
            if args.group not in keys:
                raise ValueError(f"no key for {args.group} in REUSE_KEYS")
            print(f"ci reuse: {args.group} " + ("recorded" if mark(args.group, args.sha, keys[args.group]) else "already recorded"), file=sys.stderr)
            return 0
        if not keys:
            raise ValueError("no reuse keys were handed over (`changes` made none): nothing is recorded")
        second_jobs = json.loads(os.environ.get("SECOND_JOBS") or "[]")
        run_attempt = int(os.environ.get("RUN_ATTEMPT") or 0) or None
        inputs = json.loads(os.environ.get("INPUTS_JSON") or "{}") or None
        recorded, failed = record(args.repo, args.sha, args.run_id, keys, second_jobs=second_jobs, run_attempt=run_attempt, inputs=inputs)
        print(f"ci reuse: recorded {recorded or 'nothing new'}")
        return 1 if failed else 0
    except (OSError, ValueError, subprocess.SubprocessError) as error:  # a plan that cannot be made runs everything; a record that fails records nothing
        print(f"ci reuse: {error}", file=sys.stderr)
        if args.mode in ("record", "mark"):
            print(f"::warning::ci reuse: {args.mode}: {error}")  # shown on the run page: a skipped recording costs the next commit its reuse
        if args.mode == "github":
            print("\n".join(f"{k}={v}" for k, v in github_plan({}, args.dispatch, args.shared == "true").items()))
        return 0 if args.mode == "github" else 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
