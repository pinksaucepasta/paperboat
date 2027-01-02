#!/usr/bin/env python3
"""Result reuse: a CI job group whose inputs are unchanged since a commit where the whole group was green is not run again.

A group is the jobs that share one set of inputs (cli: cli-lint, cli-extras and the five cli shards). Its key is a hash of what of the
commit the group reads:
  - the areas (module directories) it reads; of their *.go files only those its tests and builds compile (SOURCES, the import closure);
  - every file outside the areas, except the ones READERS gives to other groups: a file nobody listed is an input of every group;
  - of the two workflow files, everything but the other groups' own jobs (the whole file when its layout is not understood);
  - the matrix cells of its jobs.
Green groups are recorded as the git ref refs/ci-green/<group>/<key> pointing at the commit that was green: the one place CircleCI jobs
and GitHub jobs both read with `git ls-remote`, independent of branches and history.

  tools/ci/reuse.py plan --sha S [GROUP...]          # the keys of every group (or the named ones) as `group=key,...`: computed once per commit
  tools/ci/reuse.py hit JOB                          # CircleCI job (keys in $REUSE_KEYS): exit 0 = its group has a green donor (halt), 1 = run it
  tools/ci/reuse.py github --repo R --sha S [--dispatch --no-keys --shared true|false --linux --skip true --job JOB]   # test.yml: which GitHub job groups run (key=value lines)
  tools/ci/reuse.py record --repo R --sha S --run-id ID   # after the CI gate (keys in $REUSE_KEYS): record every group that is fully green on S
The keys are computed once per commit by the job that plans the run (CircleCI `setup`, `changes` of test.yml) and handed to the jobs; a job
without them (missing or malformed) runs, and a record without them records nothing.
tools/ci/test_reuse.py checks the tables against go.mod, the paths the modules read, the scripts the jobs run and the jobs of .circleci/continue.yml.
"""
import argparse, datetime, functools, hashlib, json, os, re, subprocess, sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import gate  # noqa: E402  (the CircleCI statuses of a commit)

REF = "refs/ci-green"
VERSION = "2"  # bump to drop every recorded result (a change of how a key is made)
# Groups with a check that reads data outside the repository (advisories, licenses, doc links): their key changes every ISO week, so a new
# finding shows within a week even when no input changed.
WEEKLY = ("server", "policy")
GO = ("shared", "relay", "cli", "edge", "helper", "server")
WEB = ("console", "admin", "packages", "marketing", "brand", "status")  # the Bun workspace of the root package.json
AREAS = GO + WEB + ("app", "docs")  # the directories only some groups read
WEB_ROOT = ("package.json", "bun.lock", "turbo.json")  # the workspace's own files: read by the groups that read one of WEB
# What a module reads besides its go.mod dependencies (derived below): an area (the drain machine is built from cli, the server tests run
# a built pbh, the console builds its WASM from cli) or one path of another area (the OpenAPI document, the helper's installer script).
EXTRA = {"shared": ("docs/site/reference", "docs/site/self-hosting"), "cli": ("server/docs", "server/internal/mint/mint.go", "helper/deploy/install.sh", "docs/site", "app/lib/core/channel_core.dart", "app/android/app/src/main/kotlin"), "edge": ("cli",), "helper": ("docs/site/self-hosting",), "server": ("helper", "cli/internal/api", "edge/internal/control", "docs/site/self-hosting"),
         "console": ("cli", "server/docs", "packages", "app/android/app/src/main/assets/fonts/JetBrainsMono-Regular.ttf"),
         "admin": ("packages", "server/docs", "server/internal/httpapi/operator_handlers.go", "server/internal/operatoractions",
                   "console/tools/passkeys-stub.mjs")}
OSES = ("xcode-27", "windows-latest")  # xcode-27: macOS 27 on Apple silicon. ARM on Linux and Windows is only built and started: PACKAGES
# The macOS and Windows jobs, the longest first; cli in two halves (tools/ci/shards.py).
PLATFORM = [*({"name": f"cli {n}/2 on {os}", "os": os, "module": "cli", "shard": str(n), "shards": "2"} for os in OSES for n in (1, 2)),
            *({"name": f"shared on {os}", "os": os, "module": "shared"} for os in OSES)]
PACKAGES = {"linux-amd64": "ubuntu-24.04", "linux-arm64": "ubuntu-24.04-arm", "windows-amd64": "windows-2025",
            "windows-arm64": "windows-11-arm", "darwin-arm64": "xcode-27"}

# Which *.go files a group reads: group -> (test roots, build roots, paths read as source). A test root is a directory prefix whose packages
# are tested (their test files and test imports count), a build root one package a job builds; from both the imports are followed. A path
# read as source (a file or a directory) counts without its test files. The closure takes every build tag and target, so it never holds less
# than `go list -deps -test`; test_reuse.py compares. Groups of WIDE read every file.
MODULE_PREFIX = "github.com/pinksaucepasta/paperboat/"
WIDE = ("policy", "skip-audit", "scim")
WASM = ("cli/cmd/browserterminal-wasm", "cli/cmd/environmentvault-wasm")
NOTICES = "shared/notices/gen"  # console/tools/build-terminal-wasm.sh, package-smoke, build-core.sh and the server image run it
SERVERS = ("server/cmd/paperboat-server", "server/ee/cmd/paperboat-server")
ROOT_TESTS = "cli/tools/root-tests.sh"  # macos-root runs the packages this script lists
SOURCES = {
    # shared/reporting/line_test.go reads the log calls of the programs that send lines
    "shared": (("shared",), (), ("server", "edge", "relay")),
    "cli": (("cli",), (), ("shared/peernetwork",)),  # stun_sources_test.go
    "relay": (("relay",), (), ()),
    # job.sh edge_extras builds the drain test binary in cli; edgehttp's interop test runs cli's tunnelmanager test
    "edge": (("edge", "cli/internal/browserterminal", "cli/internal/hostruntime/tunnelmanager"), (), ()),
    # helper/deploy/test-one-machine.sh builds the servers, the relay, the edge and the TUF tool
    "helper": (("helper",), (*SERVERS, "relay/cmd/paperboat-relay", "edge/cmd/paperboat-edge", "cli/tools/tuf-repository"), ()),
    # helper/deploy/test-two-machines.sh builds the core server, pbh and the console image
    "helper-two": ((), ("server/cmd/paperboat-server", "helper/cmd/pbh", *WASM, NOTICES), ()),
    # server tests run a built pbh and walk helper, cli's API and the shared client
    "server": (("server", "cli/internal/selfupdate"), ("helper/cmd/pbh", "cli/tools/tuf-repository"),  # .github/tests
               ("helper", "shared/client", "shared/nodelifecycle", "shared/clientreport", "cli/cmd/pb/help_text_core.go",
                "cli/cmd/pb/team_machine_command.go")),
    # server/ee/e2e builds pb and tools, the edge and relay binaries, the selfhost test binary and the browser's WASM
    "e2e": (("server/ee/e2e", "helper/internal/selfhost"), ("cli/cmd/pb", "cli/tools/tuf-repository", "cli/tools/release-plan",
             "cli/cmd/browserterminal-wasm", "edge/cmd/paperboat-edge", "relay/cmd/paperboat-relay"), ()),
    # server/ee/e2e/multi/run.sh builds pb and the server's test binary
    "e2e-multi": (("server/ee/e2e",), ("cli/cmd/pb",), ()),
    # the WASM builds, the test whose page check-shared-page.mjs screenshots, and the Go files console/lib/*.test.ts read
    "console": (("cli/internal/hostruntime/tunnelmanager",), (*WASM, NOTICES),
                ("cli/internal/browserterminal/page_js.go", "cli/internal/hostruntime/inspectorapi/service.go", "cli/internal/inspector/capture.go", "cli/internal/inspector/replay.go",
                 "cli/internal/inspector/replay_edit.go", "cli/cmd/pb/service_target.go", "shared/machineservices/services.go",
                 "cli/internal/agentskill/agentskill.go", "shared/mcpcatalog/links.go", "shared/mcpcatalog/machines.go",
                 "shared/mcpcatalog/network.go", "shared/mcpcatalog/workspace.go", "shared/devicetype/devicetype.go", "shared/policy/policy.go")),
    "admin": ((), (), ()),
    # tools/ci/web-images.sh: the console image builds its WASM, the core image the server
    "core-web": ((), (*WASM, NOTICES, "server/cmd/paperboat-server"), ()),
    # test_ssh_mac_rows.py reads these; the other smoke tests read no Go file
    "smoke": ((), (), ("cli/cmd/pb/ssh_command.go", "cli/internal/hostruntime/service/service.go", "cli/internal/hostruntime/hostinstall/tray_darwin.go")),
    "platform-shared": (("shared",), ("cli/tools/win-test-exec",), ("server", "edge", "relay")),  # tools/ci/windows-test.sh builds it for both modules
    "platform-cli": (("cli",), (), ("shared/peernetwork",)),
    "s4u": (("cli/internal/hostruntime/service", "cli/internal/hostruntimecmd"), (), ()),
    "macos-root": ((), (), ("cli",)),  # tests: ROOT_TESTS; progress_sites_test.go reads every file of cli
    "package": ((), ("cli/cmd/pb", "cli/cmd/pb-tray", "cli/tools/mkwinres", "helper/cmd/pbh", NOTICES), ()),
    "app": (("cli/appcore",), (NOTICES,), ()),
}
# Files a test of the group walks for, whatever area they are in.
SCANNED = {
    # devstack_test.go reads Dockerfiles, scripts and workflows; fault_codes_test.go every shared package, its tests too
    "server": re.compile(r"^((\.github|helper|server/deploy|relay/deploy|edge/deploy|console|admin|tools)/(.*/)?(Dockerfile[^/]*|[^/]*\.(sh|yml))"
                         r"|shared/[^/]+/[^/]+\.go)$"),
    "console": re.compile(r"^admin/(app|components|hooks|lib)/.*\.tsx?$"),  # console/lib/api-routes.test.ts
}
# shared/tufroot/release_build_test.go fails when a file other than a test names the end-to-end seam: which files do is its input.
SEAM = "e2etest|e2eRoot|e2eDownloadHost"

# Data files whose only readers are one package's go:embed (and tools/checks/error_words.py, which writes them): file -> that package's directory.
# A group keyed by package reads one only when a build compiles the package; every program links shared/redact, so the groups that run a
# module's tests (keyed by module) still read it, and so do the binary groups that build a program (the word list is in the binary).
EMBEDDED = {"shared/redact/errorwords.txt": "shared/redact", "shared/redact/gopackages.txt": "shared/redact"}


def shards(name, count):
    return [f"{name}-shard-{n}" for n in range(1, count + 1)]


# A group that proves one part against programs of others: its whole input, with the packages that part is built from.
ONLY = {"scim": ("server/ee/teamidentity", "server/ee/settings", "server/internal",
                 *(f"{m}/go.{end}" for m in GO if m not in ("shared", "server") for end in ("mod", "sum")), "shared", "server/go.mod", "server/go.sum", "go.work", "go.work.sum", ".go-version",
                 ".gitattributes", "tools/ci/job.sh", "tools/ci/options.py", "tools/ci/testwrapper.py", "tools/ci/gotest_json.py", "tools/dev/go-ensure.sh")}
# The member manifests `bun install --frozen-lockfile` and the console and admin images read of the workspace.
MEMBERS = tuple(f"{member}/package.json" for member in ("admin", "brand", "console", "marketing", "packages/ui", "status"))

# group -> (areas it reads, the jobs that must all be green: CircleCI job names, GitHub job names)
GROUPS = {
    "shared": (("shared",), ["shared"]),
    "cli": (("cli",), ["cli-lint", "cli-extras", *shards("cli", 5)]),
    "relay": (("relay",), ["relay"]),
    "edge": (("edge",), ["edge"]),
    "helper": (("helper", "relay/deploy", "edge/deploy", "cli/tools/sign-release-assets.sh"), shards("helper", 4)),
    "helper-two": (("helper", "console", *MEMBERS), ["helper-shard-5"]),  # its own group: it alone builds the console image
    "server": (("server", "app/tools", "app/android/release-cert.sha256", "cli/tools", "relay/deploy", "edge/deploy", "console/deploy", "admin/deploy",
                "marketing/src/pages/legal/privacy.astro", "admin/app/(panel)/errors/[reference]/page.tsx",
                "cli/upstream/license-exceptions.json"), ["server-lint", *shards("server", 4)]),
    "scim": ((), ["scim"]),  # ONLY
    "console": (("console", *MEMBERS), shards("console", 4)),
    "admin": (("admin", "console/patches", *MEMBERS), ["admin"]),  # bun install at the root
    "core-web": (("server", "shared", "console", "admin", *MEMBERS), ["core-web"]),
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
    "package": (("cli", "helper/deploy/build-pbh.sh"), [f"package {target}" for target in PACKAGES]),
    "app": (("app", "cli", "console/lib/terminal/themes.ts", "brand/styles/brand.css"), ["Android app"]),  # app/test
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


CIRCLE_GROUPS = tuple(dict.fromkeys([*(JOB_GROUP[name] for name in LINUX_JOBS), "skip-audit"]))
MODULE_CHECKS = ("server", "shared", "cli", "relay", "edge", "helper")
# A file outside the module directories -> the only groups that read it, besides policy, which reads everything. An entry ending in "/" or
# "_" is a prefix. What is not listed is an input of every group, so a new file is.
READERS = {
    "e2e/": ("smoke",),
    "tools/ci/job.sh": (*CIRCLE_GROUPS, "platform-shared", "platform-cli", "macos-root"),
    "tools/ci/test_": (),
    "tools/ci/skip-allowlist.txt": ("skip-audit", "server"),
    "tools/ci/skip-baseline.txt": ("skip-audit", "server"),
    **dict.fromkeys(("tools/ci/reuse.py", "tools/ci/gate.py", "tools/ci/changes.py", "tools/ci/flaky_issues.py"), ("server",)),
    "tools/release/": ("server", "core-web", "helper-two"),
    "tools/checks/": MODULE_CHECKS,
    "tools/hooks/": (), "tools/browser-files/": (), "tools/README.md": (),
    ".github/tests/": ("server",),
    ".github/actions/android-apk/": ("app", "server"),
    ".github/actions/notify-main-red/": ("server",),
    # inside a module, which its other readers only build
    "helper/deploy/test-": ("helper", "helper-two", "server"),
    ".github/workflows/release.yml": ("server", "helper", "helper-two"),
    **dict.fromkeys((f".github/workflows/{name}.yml" for name in ("nightly", "pr", "cla", "labels", "status-alive", "tuf-refresh", "tuf-rollout")), ("server",)),
    ".circleci/config.yml": ("server",),
    "README.md": ("cli", "platform-cli", "macos-root"),  # cli/cmd/pb/docs_commands_test.go
    "DESIGN.md": ("console", "admin"),  # packages/ui/lib/design.test.ts
    **dict.fromkeys(("AGENTS.md", "CHANGELOG.md", "CLA.md", "CODE_OF_CONDUCT.md", "CONTRIBUTING.md", "ROADMAP.md", "SECURITY.md", "TRADEMARKS.md",
                     "Makefile", "renovate.json"), ()),
}
# The only groups with a test or check that reads docs/ (no go:embed reaches outside its module); skip-audit stays with the modules it audits.
DOC_READERS = ("shared", "platform-shared", "cli", "platform-cli", "macos-root", "helper", "server", "skip-audit", "policy")
TEST_WORKFLOW, CIRCLE_WORKFLOW = ".github/workflows/test.yml", ".circleci/continue.yml"
# The jobs of test.yml that run only these groups; a job not named here is an input of every group.
GITHUB_JOBS = {"linux": CIRCLE_GROUPS, "skip-audit": ("skip-audit",), "platform": ("platform-shared", "platform-cli"), "s4u": ("s4u",),
               "macos-root": ("macos-root",), "package": ("package",), "app": ("app",), "ci": (), "notify-main-red": ()}


def read_by(path, group):
    """Whether `group` reads a file: what READERS says, and every group a file it does not name."""
    if group == "policy":
        return True
    entry = max((e for e in READERS if path == e or e.endswith(("/", "_", "-")) and path.startswith(e)), key=len, default=None)
    return entry is None or group in READERS[entry]


def test_jobs_of(text, group):
    """test.yml without the jobs of other groups; all of it when the layout is not the plain one."""
    if "\t" in text or ALIAS.search(text) or "\njobs:\n" not in text:
        return text
    kept, jobs, owners = [], False, None
    for line in text.split("\n"):
        if re.match(r" {0,2}#", line):
            continue
        if line and not line.startswith(" "):
            jobs, owners = line == "jobs:", None
        elif jobs and line.strip() and not line.startswith("   "):
            job = re.fullmatch(r"  ([A-Za-z0-9_-]+):\s*(#.*)?", line)
            if not job:
                return text
            owners = GITHUB_JOBS.get(job[1])
        if owners is None or group in owners:
            kept.append(line)
    return "\n".join(kept)


def circle_jobs_of(text, group):
    """continue.yml without the entries of other groups in workflow `test` (and its gate, which runs no test); all of it when not understood."""
    if "\t" in text or ALIAS.search(text):
        return text
    of_job = {}
    for name in LINUX_JOBS:
        of_job.setdefault(linux_job(name)["job"], set()).add(JOB_GROUP[name])
    of_job["skip-audit"] = {"skip-audit"}
    kept, path, entry, found = [], {}, [], False

    def flush():
        if entry:
            jobs = re.findall(r"(?:[{,] *|\n +)job: *([^,}\s]*)", "\n".join(entry))
            owners = of_job.get(jobs[0]) if len(jobs) == 1 else None
            if not entry[0].startswith("      - gate:") and (owners is None or group in owners):
                kept.extend(entry)
            entry.clear()

    for line in text.split("\n"):
        if re.match(r" {0,6}#", line) or not line.strip():
            continue
        key = re.match(r"( {0}| {2}| {4})([A-Za-z0-9_.-]+):", line)
        if key:
            path = {**{depth: name for depth, name in path.items() if depth < len(key[1])}, len(key[1]): key[2]}
        if path == {0: "workflows", 2: "test", 4: "jobs"} and not key:
            if line.startswith("      - "):
                flush()
                found = True
            elif not (entry and line.startswith("        ")):
                return text
            entry.append(line)
            continue
        flush()
        kept.append(line)
    flush()
    return "\n".join(kept) if found else text


ALIAS = re.compile(r"(^ *(- )?|: +|[\[{,] *)[&*][A-Za-z_]|<<:", re.M)  # YAML anchors, aliases and merges: a job's text is then not all it is
SLICES = {TEST_WORKFLOW: test_jobs_of, CIRCLE_WORKFLOW: circle_jobs_of}


def git(*args):
    return subprocess.run(["git", *args], capture_output=True, text=True, check=True, timeout=120).stdout


def grep(*args):
    """`git grep` that finds nothing is an empty answer, not an error."""
    try:
        return git("grep", *args)
    except subprocess.CalledProcessError as error:
        if error.returncode != 1:
            raise
        return ""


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
def files(rev):
    """{path: "mode sha"} of every file of a commit."""
    entries = (entry.split("\t", 1) for entry in git("ls-tree", "-r", "-z", rev).split("\0") if entry)
    return {name: f"{meta.split()[0]} {meta.split()[2]}" for meta, name in entries}


@functools.lru_cache(maxsize=None)
def go_graph(rev):
    """({directory: its .go files}, {.go file: the repository directories it imports}). Every quoted package path counts as an import."""
    packages, imports = {}, {}
    for name in files(rev):
        if name.endswith(".go") and name.split("/")[0] in GO:
            packages.setdefault(name.rsplit("/", 1)[0], []).append(name)
    quoted = "[\"`]" + MODULE_PREFIX + "[^\"`]*[\"`]"
    for line in grep("-a", "-z", "-o", "--no-color", "--full-name", "-E", quoted, rev, "--", "*.go").split("\n"):
        if line:
            name, match = line.split("\0")
            imports.setdefault(name[len(rev) + 1:], []).append(match[len(MODULE_PREFIX) + 1:-1])
    return packages, imports


def under(path, prefixes):
    return any(path == p or path.startswith(p + "/") for p in prefixes)


@functools.lru_cache(maxsize=None)
def compiled(group, rev):
    """(the .go files the group reads, the package directories they are in) at the commit `rev`, or None: read every file."""
    if group in WIDE:
        return None
    tests, builds, reads = SOURCES[group]
    if group == "macos-root":
        tests = tuple("cli/" + p for p in re.findall(r"\./((?:internal|cmd)/[\w/-]+)", git("show", f"{rev}:{ROOT_TESTS}")))
        builds = builds if tests else (ROOT_TESTS,)  # a list that cannot be read: a missing package, so every file
    try:
        return closure(rev, tests, builds, reads)
    except LookupError as error:  # a root that moved: what it compiled is unknown
        print(f"ci reuse: {group}: keyed by every file, no Go package at: {error}", file=sys.stderr)
        return None


def closure(rev, tests, builds, reads=()):
    """(.go files, package directories) of testing the packages under `tests` and building `builds` (see SOURCES)."""
    packages, imports = go_graph(rev)
    tested = {d for d in packages if under(d, tests)}
    missing = [t for t in tests if not any(under(d, (t,)) for d in tested)] + [b for b in builds if b not in packages]
    if missing:
        raise LookupError(", ".join(missing))
    found, seen, todo = set(), set(), [*tested, *builds]
    while todo:
        directory = todo.pop()
        if directory not in seen and directory in packages:
            seen.add(directory)
            for name in packages[directory]:
                if directory in tested or not name.endswith("_test.go"):
                    found.add(name)
                    todo += imports.get(name, ())
    found |= {n for d, names in packages.items() for n in names if not n.endswith("_test.go") and under(n, reads)}
    return found, seen


def names_seen(group, rev):
    """What a test of the group reads of files it does not read: their names."""
    if group in ("shared", "platform-shared"):
        found = (line[len(rev) + 1:] for line in grep("-I", "-l", "-z", "--full-name", "-E", SEAM, rev, "--").split("\0") if line)
        return sorted(p for p in found if not p.endswith("_test.go") and not any(d.startswith(".") for d in p.split("/")[:-1]))
    if group == "server":  # .github/tests/test_labels.py: every top-level folder has a label
        return sorted({p.split("/")[0] for p in files(rev) if "/" in p})
    if group == "admin":  # packages/ui/lib/one-copy.test.ts: no app has a file of a shared one's name
        return sorted(p for p in files(rev) if under(p, ("console/components", "console/hooks", "console/lib")))
    return []


def includes(path, group, read, paths, source):
    """Whether `path` is an input of `group`: read/paths = expand() of its areas, source = compiled() of it."""
    area = path.split("/")[0]
    if area not in AREAS and not (area in WEB_ROOT and not read & set(WEB)):
        return area not in WEB_ROOT and read_by(path, group)
    if area == "docs" and group not in DOC_READERS:
        return False
    if not read_by(path, group):
        return False
    if source is None:
        return area in read or under(path, paths)
    found, packages = source
    if path in EMBEDDED and not any(f.startswith(EMBEDDED[path] + "/") for f in found):
        return False
    if path.endswith(".go") and area in GO:
        return path in found or area not in read and under(path, paths)
    if area in read or under(path, paths):
        return True
    # a package compiled from an area the group does not otherwise read: its other files too (embedded data, test lists)
    parts = path.split("/")
    return any("/".join(parts[:n]) in packages for n in range(1, len(parts)))


def inputs_of(group, rev):
    """The files of the commit `rev` (a sha) a group reads."""
    tree = files(rev)
    if group in ONLY:
        inputs = {p for p in tree if under(p, ONLY[group]) or p in SLICES}
    else:
        read, paths = expand(GROUPS[group][0], rev)
        source = compiled(group, rev)
        inputs = {p for p in tree if includes(p, group, read, paths, source)}
        if source and source[0]:  # the workspace picks one version of a dependency from every module's requirements
            inputs |= {p for p in tree if under(p, [f"{m}/go.{end}" for m in GO for end in ("mod", "sum")])}
        if group in SCANNED:
            inputs |= {p for p in tree if SCANNED[group].search(p)}
    return inputs


def key(group, rev="HEAD"):
    rev = git("rev-parse", "--verify", f"{rev}^{{commit}}").strip()  # the sha: "HEAD" moves
    tree = files(rev)
    lines = []
    for path in sorted(inputs_of(group, rev)):
        if path in SLICES and group != "policy" and not (group == "server" and path == TEST_WORKFLOW):  # those two read the files as files
            text = SLICES[path](git("show", f"{rev}:{path}"), group)
            lines.append(f"{path} {hashlib.sha256(text.encode()).hexdigest()}\n")
        else:
            lines.append(f"{path} {tree[path]}\n")
    jobs = GROUPS[group][1]  # the cells test.yml is given come from this file
    cells = [jobs, [linux_job(name) for name in jobs if name in LINUX_JOBS], [cell for cell in PLATFORM if cell["name"] in jobs],
             PACKAGES if group == "package" else None, names_seen(group, rev)]
    week = datetime.date.today().strftime("%G-W%V") if group in WEEKLY else ""
    return hashlib.sha256(f"ci-reuse-{VERSION} {group} {week}\n{json.dumps(cells)}\n{''.join(lines)}".encode()).hexdigest()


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
    states = {re.sub("^" + re.escape(gate.PREFIX + ": "), "", name): v for name, v in gate.circle_jobs(repo, sha, fetch).items()}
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
