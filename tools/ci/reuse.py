#!/usr/bin/env python3
"""Result reuse: a CI job group whose inputs are unchanged since a commit where the whole group was green is not run again.

A group is the jobs that share one set of inputs (cli: cli-lint, cli-extras and the five cli shards). Its key is a hash of the commit's root tree
without the areas the group cannot read (Bazel's action key: the digests of the declared inputs; a Go test-cache key is the same idea).
Everything that is not a module directory (tools/, .github/, .circleci/, go.work, .go-version, e2e/, ...) is an input of every
group, so a change there reruns everything; a change inside a module directory reruns the groups that can read that module (its go.mod
dependencies, EXTRA below) and no other. Green groups are recorded as the git ref refs/ci-green/<group>/<key> pointing at the commit
that was green: the one place CircleCI jobs and GitHub jobs both read with `git ls-remote`, independent of branches and history.

  tools/ci/reuse.py plan --sha S [GROUP...]          # the keys of every group (or the named ones) as `group=key,...`: computed once per commit
  tools/ci/reuse.py hit JOB                          # CircleCI job (keys in $REUSE_KEYS): exit 0 = its group has a green donor (halt), 1 = run it
  tools/ci/reuse.py github --repo R --sha S [--dispatch --no-keys --shared true|false --linux --skip true --job JOB]   # test.yml: which GitHub job groups run (key=value lines)
  tools/ci/reuse.py record --repo R --sha S --run-id ID   # after the CI gate (keys in $REUSE_KEYS): record every group that is fully green on S
The keys (a go list per build, so Go) are computed once per commit by the job that plans the run (CircleCI `setup`, `changes` of test.yml) and handed to the jobs; a job without them (missing or malformed) runs, and a record without them records nothing.
A group that only builds binaries from a module is keyed by the Go source its builds compile (PACKAGE_KEYS: `go list -deps`), not by the module;
when the listing fails the group is keyed by module. A group's key leaves out the `*_test.go` files of the modules it does not run tests of (TESTS below): a test-only change reruns the groups
that run those tests, not the ones that only build or read the module's other files.
tools/ci/test_reuse.py checks the module table against go.mod, the paths the modules read and the jobs of .circleci/continue.yml.
"""
import argparse, atexit, collections, datetime, functools, hashlib, json, os, re, shutil, subprocess, sys, tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import gate  # noqa: E402  (the CircleCI statuses of a commit)

REF = "refs/ci-green"
VERSION = "1"  # bump to drop every recorded result (a change of how a key is made)
# Groups with a check that reads data outside the repository (advisories, licenses, doc links): their key changes every ISO week, so a new
# finding shows within a week even when no input changed.
WEEKLY = ("server", "policy")
GO = ("shared", "relay", "cli", "edge", "helper", "server")
WEB = ("console", "admin", "packages", "marketing", "brand", "status")  # the Bun workspace of the root package.json
AREAS = GO + WEB + ("app", "docs")  # the directories only some groups read
WEB_ROOT = ("package.json", "bun.lock", "turbo.json")  # the workspace's own files: read by the groups that read one of WEB
# What a module reads besides its go.mod dependencies (derived below): an area (the drain machine is built from cli, the server tests run
# a built pbh, the console builds its WASM from cli) or one path of another area (the OpenAPI document, the helper's installer script).
EXTRA = {"shared": ("docs/site/reference", "docs/site/self-hosting"), "cli": ("server/docs", "server/internal/mint/mint.go", "helper/deploy", "docs/site", "app/lib/core/channel_core.dart", "app/android/app/src/main/kotlin"), "edge": ("cli",), "helper": ("docs/site/self-hosting",), "server": ("helper", "cli/internal/api", "edge/internal/control", "docs/site/self-hosting"),
         "console": ("cli", "server/docs", "packages", "app/android/app/src/main/assets/fonts/JetBrainsMono-Regular.ttf"),
         "admin": ("packages", "server/docs", "server/internal/httpapi/operator_handlers.go", "server/internal/operatoractions",
                   "console/tools/passkeys-stub.mjs")}
# The areas (or one path inside an area) whose *_test.go files a group reads: it runs their `go test` (or builds a test binary, or scans them).
# A group not named here reads no test file; a module's tests are no input of a group that only builds or reads the module.
TESTS = {"shared": ("shared",), "cli": ("cli",), "relay": ("relay",), "helper": ("helper",), "server": ("server",),
         "edge": ("edge", "cli/internal/browserterminal"),  # job.sh edge_extras: the drain test binary is built in cli
         "e2e": ("server", "helper/internal/selfhost"),  # TestE2ECore (server/ee/e2e) builds the selfhost test binary
         "e2e-multi": ("server",),  # server/ee/e2e/multi/run.sh builds server/ee/e2e's test binary
         "policy": AREAS,  # check_domains.py scans every tracked file, test_ci_shards.py reads a server test
         "app": ("cli/appcore",), "skip-audit": GO, "platform-shared": ("shared",), "platform-cli": ("cli",), "s4u": ("cli",), "macos-root": ("cli",)}

OSES = ("xcode-27", "windows-latest", "windows-11-arm")  # xcode-27: macOS 27 on Apple silicon
# The macOS and Windows jobs, the longest first; cli in two halves (tools/ci/shards.py).
PLATFORM = [*({"name": f"cli {n}/2 on {os}", "os": os, "module": "cli", "shard": str(n), "shards": "2"} for os in OSES for n in (1, 2)),
            *({"name": f"shared on {os}", "os": os, "module": "shared"} for os in OSES)]
PACKAGES = {"linux-amd64": "ubuntu-24.04", "linux-arm64": "ubuntu-24.04-arm", "windows-amd64": "windows-2025",
            "windows-arm64": "windows-11-arm", "darwin-arm64": "xcode-27"}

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
    # e2e_core_edge_test.go:57-59 the edge and relay binaries and the selfhost test binary; the test run itself is server/ee/e2e
    # e2e_browser_terminal_test.go builds the browser's WASM
    "e2e": ((Build("cli", ("./cmd/browserterminal-wasm",), WASM), Build("cli", ("./cmd/pb", "./tools/tuf-repository", "./tools/release-plan"), LINUX, E2E_TAGS),
             Build("edge", ("./cmd/paperboat-edge",), AMD64), Build("relay", ("./cmd/paperboat-relay",), AMD64),
             Build("helper", ("./internal/selfhost",), AMD64, test=True, cgo="1"), Build("server", ("./ee/e2e",), AMD64, ("", "coreedition"), test=True, cgo="1")), (), None),
    # server/ee/e2e/multi/run.sh:51 builds pb, :54 the server's test binary
    "e2e-multi": ((PB._replace(targets=AMD64), Build("server", ("./ee/e2e",), AMD64, test=True, cgo="1")), (), None),
    # test_ssh_mac_rows.py reads these; the other smoke tests read no Go file
    "smoke": ((), ("cli/cmd/pb/ssh_command.go", "cli/internal/hostruntime/service/service.go", "cli/internal/hostruntime/hostinstall/tray_darwin.go"), None),
    # cli/tools/package-smoke.sh and .ps1 build pb for the release targets (build-release-asset.sh mkwinres for the Windows resources)
    "package": ((Build("cli", ("./cmd/pb",), ALL_PB), Build("cli", ("./tools/mkwinres",), (("linux", "amd64"), ("windows", "amd64")))), (), None),
    # tools/ci/job.sh edge_extras: the drain machine's test binary is built in cli
    "edge": ((Build("cli", ("./internal/browserterminal",), AMD64, test=True, cgo="1"),), (), ("cli",)),
    # console/tools/build-terminal-wasm.sh and build-environment-vault-wasm.sh
    # and console/tools/check-shared-page.mjs, which screenshots the page tunnelmanager's test writes
    "console": ((Build("cli", ("./cmd/browserterminal-wasm", "./cmd/environmentvault-wasm"), WASM),
                 Build("cli", ("./internal/hostruntime/tunnelmanager",), AMD64, test=True, cgo="1")),
                # Go files console/lib/*.test.ts read: inspector/channel, services, mcp-agents, device-type, policy
                ("cli/internal/hostruntime/inspectorapi/service.go", "cli/internal/inspector/capture.go", "cli/internal/inspector/replay.go",
                 "cli/internal/inspector/replay_edit.go", "cli/cmd/pb/service_target.go", "shared/machineservices/services.go",
                 "cli/internal/agentskill/agentskill.go", "shared/mcpcatalog/links.go", "shared/mcpcatalog/machines.go",
                 "shared/mcpcatalog/network.go", "shared/mcpcatalog/workspace.go", "shared/devicetype/devicetype.go", "shared/policy/policy.go"), None),
    # tools/ci/web-images.sh: the console image builds its WASM, the core image the server
    "core-web": ((Build("cli", ("./cmd/browserterminal-wasm", "./cmd/environmentvault-wasm"), WASM),
                  Build("server", ("./cmd/paperboat-server",), AMD64)), (), None),
}

# Data files whose only readers are one package's go:embed (and tools/checks/error_words.py, which writes them): file -> that package's directory.
# A group keyed by package reads one only when a build compiles the package; every program links shared/redact, so the groups that run a
# module's tests (keyed by module) still read it, and so do the binary groups that build a program (the word list is in the binary).
EMBEDDED = {"shared/redact/errorwords.txt": "shared/redact", "shared/redact/gopackages.txt": "shared/redact"}


def shards(name, count):
    return [f"{name}-shard-{n}" for n in range(1, count + 1)]


# A group that proves one part against programs of others: its whole input, with the packages that part is built from.
ONLY = {"scim": ("server/ee/teamidentity", "server/internal", "shared", "server/go.mod", "tools/ci/job.sh")}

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
    "e2e": (("cli", "server", "edge", "relay", "helper", "shared", "console/public/terminal"), [*shards("e2e", 5),
            "TestE2ECore", "TestE2EServices", "TestE2ETeamServices", "TestE2EPrivateUDP", "TestE2EScopedToken", "TestE2EConsoleTunnel",
            "TestE2EEdgeMoves", "TestE2ETwoAccountsOneNode", "TestE2ECoreEdition", "TestE2EUpdateStreams",
            "TestE2EUpdateIdleStreams", "TestE2EUpdateAccess", "TestE2ERelayRestart", "TestE2EBadNetwork",
            "TestE2EAppCore", "TestE2EDeviceTunnel", "TestE2EBrowserTerminal", "TestE2EMemberRemoved",
            "TestE2EMemberRemovedAfterAnOutage", "TestE2ELinkTiming", "TestE2ETeamEnvReachesAMember"]),
    "e2e-multi": (("cli", "server", "edge", "relay", "helper", "shared"), ["e2e-multi"]),
    "skip-audit": (GO, ["skip-audit"]),
    "platform-shared": (("shared",), [cell["name"] for cell in PLATFORM if cell["module"] == "shared"]),
    "platform-cli": (("cli",), [cell["name"] for cell in PLATFORM if cell["module"] == "cli"]),
    "s4u": (("cli",), ["Windows logged-out S4U"]),
    "macos-root": (("cli",), ["cli root on macOS"]),
    "package": (("cli",), [f"package {target}" for target in PACKAGES]),
    "app": (("app", "cli"), ["Android app"]),
}
JOB_GROUP = {job: group for group, (_, jobs) in GROUPS.items() for job in jobs}

# The Linux jobs when GitHub's machines run them (tools/README.md "Who runs the Linux tests"): the jobs of .circleci/continue.yml, the longest first,
# because about 20 run at once. tools/ci/test_circle.py compares both.
LINUX_JOBS = """console-shard-4 cli-lint e2e-shard-1 console-shard-2 policy console-shard-3 admin TestE2ECore
    server-shard-4 cli-extras server-shard-3 TestE2EUpdateIdleStreams TestE2EUpdateStreams TestE2ERelayRestart e2e-shard-3
    e2e-shard-2 e2e-shard-4 e2e-shard-5 server-lint helper-shard-1 cli-shard-1
    TestE2EBadNetwork TestE2EUpdateAccess cli-shard-3 helper-shard-4 TestE2EMemberRemovedAfterAnOutage helper-shard-5 console-shard-1
    TestE2EMemberRemoved shared core-web server-shard-1 server-shard-2 TestE2ELinkTiming edge cli-shard-2 TestE2EServices TestE2ETeamServices
    cli-shard-4 cli-shard-5 helper-shard-3 e2e-multi helper-shard-2 TestE2ECoreEdition TestE2EPrivateUDP TestE2EEdgeMoves
    TestE2ETwoAccountsOneNode TestE2EScopedToken scim TestE2EAppCore TestE2EBrowserTerminal TestE2ETeamEnvReachesAMember TestE2EDeviceTunnel
    TestE2EConsoleTunnel smoke relay""".split()
LINT = {"cli-lint": "checks", "cli-extras": "extras", "server-lint": "1"}


def linux_job(name):
    """The matrix cell of a Linux job: its name, its job of tools/ci/job.sh and its settings."""
    job, _, shard = name.partition("-shard-")
    if shard:
        return {"name": name, "job": job, "shard": shard, "shards": str(sum(n.startswith(f"{job}-shard-") for n in LINUX_JOBS))}
    if name in LINT:
        return {"name": name, "job": name.split("-")[0], "lint": LINT[name]}
    return {"name": name, "job": "e2e", "test": name} if name.startswith("TestE2E") else {"name": name, "job": name}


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
    """The directory of exactly .go-version's Go (tools/dev/go-ensure.sh), or None."""
    try:
        done = subprocess.run([str(Path(__file__).resolve().parents[1] / "dev/go-ensure.sh")], capture_output=True, text=True, timeout=600)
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
        if (name in AREAS and name not in read) or (name in WEB_ROOT and not read & set(WEB)):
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


def github_plan(keys, dispatch=False, shared=True, find=donor, linux=False, skip=False, job="", packages=""):
    """The outputs of test.yml's `changes` job: which GitHub job groups run (matrix JSON and flags) and which were reused.
    A dispatched run (a narrowed one, by hand) reuses nothing and has no package jobs; shared=false is a cli package shard. linux: the Linux jobs run here too; skip: only what no code test reads
    changed (tools/ci/changes.py), so of them only policy; job: one Linux job by hand and nothing else, or `platform`, every macOS and Windows job;
    packages: cli packages given by hand, which the halves of cli would each test."""
    def run(group):  # a group without a key (the plan could not make it) runs
        return dispatch or group not in keys or not find(group, keys[group])
    wanted = {"platform-shared": shared, "platform-cli": True, "s4u": shared, "macos-root": shared, "package": not dispatch, "app": shared,
              **({g: not skip or g == "policy" for g in [*dict.fromkeys(JOB_GROUP[n] for n in LINUX_JOBS), "skip-audit"]} if linux else {})}
    if job:
        wanted = {g: job == "platform" and g in ("platform-shared", "platform-cli", "s4u", "macos-root", "package") for g in wanted}
    runs = {g for g, want in wanted.items() if want and run(g)}
    reused = [g for g in wanted if wanted[g] and g not in runs]
    platform = [cell for cell in PLATFORM if f"platform-{cell['module']}" in runs]
    if packages:
        platform = [{"name": f"{module} on {os}", "os": os, "module": module} for os, module in dict.fromkeys((c["os"], c["module"]) for c in platform)]
    packages = [{"target": t, "runs_on": on} for t, on in PACKAGES.items()] if "package" in runs else []
    cells = [linux_job(name) for name in LINUX_JOBS if JOB_GROUP[name] in runs]
    if job and job != "platform":  # never a full job's name: its result must not stand for the full job (record)
        cells = [{"name": f"narrow-{job}", "job": job}]
    return {"platform": json.dumps({"include": platform}),
            "linux": json.dumps({"include": cells}), "run_linux": str(bool(cells)).lower(), "run_skip_audit": str("skip-audit" in runs).lower(),
            "package": json.dumps({"include": packages}), "run_platform": str(bool(platform)).lower(),
            "run_s4u": str("s4u" in runs).lower(), "run_macos_root": str("macos-root" in runs).lower(),
            "run_package": str(bool(packages)).lower(), "run_app": str("app" in runs).lower(),
            "reused": ",".join(reused), "keys": encode(keys)}


def green_groups(states):
    """Groups whose jobs all succeeded; states = {job name: 'success' | other}."""
    return [g for g, (_, jobs) in GROUPS.items() if all(states.get(j) == "success" for j in jobs)]


def record(repo, sha, run_id, keys, fetch=gate.gh, run=git):
    """Record the groups that are fully green on `sha` under the keys the jobs looked up (a group without a key is not recorded)."""
    states = {name.removeprefix(gate.PREFIX + ": "): v for name, v in gate.circle_jobs(repo, sha, fetch).items()}
    jobs = [j for page in gate.pages(fetch(f"repos/{repo}/actions/runs/{run_id}/jobs?per_page=100")) for j in page.get("jobs", [])]
    states.update({j["name"]: j.get("conclusion") for j in jobs if j.get("conclusion") != "skipped"})  # skipped here may be green on CircleCI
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
    modes.choices["github"].add_argument("--linux", action="store_true")
    modes.choices["github"].add_argument("--skip", default="")
    modes.choices["github"].add_argument("--job", default="")
    modes.choices["github"].add_argument("--packages", default="")
    modes.choices["record"].add_argument("--run-id", required=True)
    modes.add_parser("plan").add_argument("--sha", required=True)
    modes.choices["plan"].add_argument("groups", nargs="*")  # no choices: the old Python of CircleCI's setup image (3.8) refuses an empty list then
    args = parser.parse_args(argv)
    keys = decode(os.environ.get("REUSE_KEYS"))  # handed over by the job that planned the run
    if args.mode == "github":  # a narrowed run has no Linux jobs but the one it names
        linux = {"linux": args.linux and not args.no_keys, "skip": args.skip == "true", "job": args.job, "packages": args.packages}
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
            plan = github_plan(keys, args.dispatch, args.shared == "true", **linux)
            print("\n".join(f"{k}={v}" for k, v in plan.items()))
            print(f"ci reuse: reused groups: {plan['reused'] or 'none'}", file=sys.stderr)
            return 0
        if not keys:
            raise ValueError("no reuse keys were handed over (`changes` made none): nothing is recorded")
        recorded, failed = record(args.repo, args.sha, args.run_id, keys)
        print(f"ci reuse: recorded {recorded or 'nothing new'}")
        return 1 if failed else 0
    except (OSError, ValueError, subprocess.SubprocessError) as error:  # a plan that cannot be made runs everything; a record that fails records nothing
        print(f"ci reuse: {error}", file=sys.stderr)
        if args.mode == "record":
            print(f"::warning::ci reuse: {args.mode}: {error}")  # shown on the run page: a skipped recording costs the next commit its reuse
        if args.mode == "github":
            print("\n".join(f"{k}={v}" for k, v in github_plan({}, args.dispatch, args.shared == "true", **linux).items()))
        return 0 if args.mode == "github" else 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
