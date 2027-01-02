"""reuse.py: a job group is reused only while its inputs are unchanged.
Run: python3 tools/ci/test_reuse.py"""
import ast, json, os, re, subprocess, sys, tempfile, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import reuse
import test_circle

ROOT = Path(__file__).resolve().parents[2]
ALL = set(reuse.GROUPS) - set(reuse.ONLY)
GO_MODULES = set(reuse.GO)


def sh(*args, cwd):
    return subprocess.run(args, cwd=cwd, capture_output=True, text=True, check=True).stdout


def commit(repo, files):
    for name, text in files.items():
        path = Path(repo, name)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)
    sh("git", "add", "-A", cwd=repo)
    sh("git", "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-qm", "c", cwd=repo)
    return sh("git", "rev-parse", "HEAD", cwd=repo).strip()


# group -> (a change that runs it again, a change that does not). A path ending in "_test.go" or ".go" is a Go file of that package.
CASES = {
    "shared": ("shared/lib/a_test.go", "cli/internal/unused/x.go"),
    "cli": ("cli/internal/unused/x.go", "shared/unused/x.go"),
    "relay": ("shared/lib/lib.go", "shared/unused/x.go"),
    "edge": ("cli/internal/browserterminal/a_test.go", "cli/internal/unused/x.go"),
    "helper": ("edge/cmd/paperboat-edge/new.go", "server/internal/unused/x.go"),
    "helper-two": ("console/file.txt", "relay/cmd/paperboat-relay/new.go"),
    "server": ("helper/internal/other/x.go", "cli/internal/unused/x.go"),
    "scim": ("server/ee/teamidentity/x.go", "server/ee/routes/x.go"),
    "console": ("shared/notices/gen/new.go", "cli/internal/unused/x.go"),
    "admin": ("server/internal/operatoractions/x.go", "shared/lib/lib.go"),
    "core-web": ("server/cmd/paperboat-server/new.go", "server/internal/unused/x.go"),
    "smoke": ("cli/cmd/pb/ssh_command.go", "tools/release/x.py"),
    "policy": ("marketing/file.txt", None),
    "e2e": ("helper/internal/selfhost/a_test.go", "cli/cmd/pb/a_test.go"),
    "e2e-multi": ("cli/cmd/pb/new.go", "edge/internal/unused/x.go"),
    "skip-audit": ("relay/a_test.go", "e2e/checks/x.py"),
    "platform-shared": ("cli/tools/win-test-exec/elevated_tests.txt", "cli/internal/unused/x.go"),
    "platform-cli": ("README.md", "shared/unused/x.go"),
    "s4u": ("cli/internal/hostruntimecmd/a_test.go", "cli/internal/unused/x.go"),
    "macos-root": ("cli/internal/localapi/a_test.go", "tools/release/x.py"),
    "package": ("cli/cmd/pb-tray/new.go", "cli/cmd/pb/a_test.go"),
    "app": ("cli/appcore/a_test.go", "cli/internal/unused/x.go"),
}


def committed(path):
    return subprocess.run(["git", "show", f"HEAD:{path}"], cwd=ROOT, capture_output=True, text=True, check=True).stdout


def tree():
    """A tiny repository shaped like this one: a Go package at every root of SOURCES, the real go.mod and workflow files."""
    go = lambda *imports: "package p\n\nimport (\n" + "".join(f'\t_ "{reuse.MODULE_PREFIX}{i}"\n' for i in imports) + ")\n"
    files = {f"{a}/file.txt": "1" for a in reuse.AREAS} | {"go.work": "1", "package.json": "1", "bun.lock": "1", "turbo.json": "1", "README.md": "1",
                                                          "server/docs/openapi.json": "1", "helper/deploy/install.sh": "1", "e2e/checks/x.py": "1"}
    roots = {r for tests, builds, _ in reuse.SOURCES.values() for r in (*tests, *builds)} | {f"cli/{p}" for p in re.findall(
        r"\./((?:internal|cmd)/[\w/-]+)", committed(reuse.ROOT_TESTS))} | set(reuse.SOURCES["smoke"][2] and ())
    for root in roots:
        files[f"{root}/main.go"] = go("shared/lib", "shared/redact")
    files |= {f"{d}/a_test.go": go() for d in (*roots, "shared/lib", "relay", "edge", "server")}
    files |= {"shared/lib/lib.go": go(), "shared/unused/x.go": go(), "cli/internal/unused/x.go": go(), "server/internal/unused/x.go": go(),
              "edge/internal/unused/x.go": go(), "cli/cmd/pb/ssh_command.go": go(), "shared/redact/redact.go": go(), "shared/redact/errorwords.txt": "1",
              reuse.ROOT_TESTS: committed(reuse.ROOT_TESTS)}
    files |= {f"{m}/go.mod": committed(f"{m}/go.mod") for m in GO_MODULES}
    files |= {path: committed(path) for path in reuse.SLICES}
    return files


class Keys(unittest.TestCase):
    """Which groups a change runs again."""

    @classmethod
    def setUpClass(cls):
        cls.dir = tempfile.TemporaryDirectory()
        cls.cwd = os.getcwd()
        os.chdir(cls.dir.name)
        sh("git", "init", "-q", cwd=cls.dir.name)
        cls.base = commit(cls.dir.name, tree())
        cls.before = {g: reuse.key(g, cls.base) for g in reuse.GROUPS}

    @classmethod
    def tearDownClass(cls):
        os.chdir(cls.cwd)
        cls.dir.cleanup()

    def changed(self, path, text=None):
        """The groups whose key differs when `path` is edited or added."""
        self.addCleanup(sh, "git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        old = Path(path).read_text() if Path(path).is_file() else ""
        commit(self.dir.name, {path: old + "\n// changed\n" if text is None else text})
        found = {g for g in reuse.GROUPS if reuse.key(g, "HEAD") != self.before[g]}
        sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        return found

    def test_every_group_has_a_change_that_runs_it_and_one_that_does_not(self):
        self.assertEqual(set(CASES), set(reuse.GROUPS))
        for group, (runs, stays) in CASES.items():
            with self.subTest(group=group):
                self.assertIn(group, self.changed(runs), runs)
                if stays:
                    self.assertNotIn(group, self.changed(stays), stays)

    def test_a_file_a_test_reads_runs_its_group(self):
        for group, paths in READ_BY_A_TEST.items():
            for path in paths:
                with self.subTest(group=group, path=path):
                    self.assertIn(group, self.changed(path))
        self.assertIn("shared", self.changed("cli/internal/unused/x.go", "// e2e" + "test\n"), "a new file naming the seam")

    def test_a_documentation_page_runs_only_the_groups_that_read_the_documentation(self):
        for page in ("docs/site/machines.mdx", "docs/site/reference/pb/pb.mdx", "docs/site/self-hosting/settings.mdx"):
            with self.subTest(page=page):
                found = self.changed(page)
                for group in ("relay", "edge", "helper-two", "scim", "console", "admin", "core-web", "smoke", "e2e", "e2e-multi", "s4u", "package", "app"):
                    self.assertNotIn(group, found)
                self.assertTrue({"cli", "policy"} <= found, found)
                self.assertEqual("shared" in found, page != "docs/site/machines.mdx", "shared reads the reference and self-hosting pages")

    def test_a_new_file_outside_the_module_directories_runs_everything(self):
        for path in ("tools/new.sh", "tools/dev/go-ensure.sh", ".github/actions/new/action.yml", "NEW.md", "go.work", ".go-version", "newdir/x"):
            with self.subTest(path=path):
                scim = set() if path in reuse.ONLY["scim"] else {"scim"}  # its inputs are a list of their own
                self.assertEqual(self.changed(path), set(reuse.GROUPS) - scim)

    def test_a_script_of_the_installation_tests_runs_only_what_reads_it(self):
        readers = {g for g in reuse.GROUPS if reuse.read_by("helper/deploy/test-one-machine.sh", g)}
        self.assertEqual(readers, {"helper", "helper-two", "server", "policy"})
        self.assertTrue(all(reuse.read_by("helper/deploy/install.sh", g) for g in reuse.GROUPS))

    def test_a_requirement_of_any_module_runs_every_group_that_builds_go(self):
        self.assertTrue(set(reuse.GROUPS) - {"admin", "smoke", "scim"} <= self.changed("edge/go.sum", "x"))

    def test_the_error_word_list_runs_every_group_that_compiles_redact(self):
        found = self.changed("shared/redact/errorwords.txt", "2")
        self.assertEqual(set(reuse.GROUPS) - found, {"admin", "smoke"})

    def test_a_workflow_job_runs_only_its_own_groups(self):
        test, circle = reuse.TEST_WORKFLOW, reuse.CIRCLE_WORKFLOW
        edit = lambda path, old, new: self.changed(path, Path(path).read_text().replace(old, new, 1))
        self.assertEqual(edit(test, "name: Windows logged-out S4U\n", "name: Windows logged-out S4U # x\n    env: {A: b}\n"), {"s4u", "server", "policy"})
        self.assertEqual(edit(circle, "{name: admin, job: admin}", "{name: admin, job: admin, size: medium}"), {"admin", "policy"})
        self.assertEqual(edit(circle, 'shards: "4"\n      - ci: {name: scim', 'shards: "3"\n      - ci: {name: scim'), {"server", "policy"})
        everyone = set(reuse.GROUPS)
        self.assertEqual(edit(circle, "resource_class: << parameters.size >>", "resource_class: large"), everyone)
        self.assertEqual(edit(test, "timeout-minutes: 10\n", "timeout-minutes: 11\n"), everyone)

    def test_a_workflow_that_is_not_understood_is_read_whole(self):
        for path in reuse.SLICES:
            text = Path(path).read_text()
            for broken in (text + "x: &a 1\n", text.replace("\njobs:\n", "\njobs:\n\t\n", 1)):
                for group in ("admin", "app"):
                    self.assertEqual(reuse.SLICES[path](broken, group), broken)
        odd = Path(reuse.TEST_WORKFLOW).read_text().replace("\n  s4u:\n", '\n  "s4u":\n')
        self.assertEqual(reuse.test_jobs_of(odd, "app"), odd)

    def test_the_real_workflows_are_understood(self):
        for path, cut in reuse.SLICES.items():
            text = committed(path)
            self.assertLess(len(cut(text, "admin")), len(text) * 0.7, path)

    def test_a_root_that_moved_keys_the_group_by_every_file(self):
        self.addCleanup(sh, "git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        sh("git", "rm", "-qr", "cli/cmd/pb-tray", cwd=self.dir.name)
        sh("git", "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-qm", "gone", cwd=self.dir.name)
        gone = sh("git", "rev-parse", "HEAD", cwd=self.dir.name).strip()
        self.assertIsNone(reuse.compiled("package", gone))
        self.assertIn("cli/internal/unused/x.go", reuse.inputs_of("package", gone))

    def test_the_server_and_policy_keys_change_every_week_and_the_others_do_not(self):
        import datetime
        real = reuse.datetime.date
        class Later(real):
            @classmethod
            def today(cls):
                return real.today() + datetime.timedelta(days=7)
        reuse.datetime.date = Later
        try:
            self.assertEqual({g for g in reuse.GROUPS if reuse.key(g, self.base) != self.before[g]}, set(reuse.WEEKLY))
        finally:
            reuse.datetime.date = real


# group -> a file only a test of it reads, by name or from another area (the audit of non-import reads)
READ_BY_A_TEST = {
    "shared": ("server/internal/unused/x.go",), "platform-shared": ("relay/cmd/paperboat-relay/main.go",),
    "cli": ("shared/peernetwork/x.go", "server/internal/mint/mint.go"), "macos-root": ("cli/internal/unused/x.go",),
    "server": ("cli/cmd/pb/team_machine_command.go", "shared/unused/a_test.go", "marketing/src/pages/legal/privacy.astro",
               "admin/app/(panel)/errors/[reference]/page.tsx", "cli/upstream/license-exceptions.json", "newfolder/x"),
    "console": ("admin/lib/x.ts",), "admin": ("console/components/new.tsx", "console/patches/x.patch"), "app": ("brand/styles/brand.css",),
    "scim": ("cli/go.mod", "relay/go.sum"),
}


MODULE_GROUPS = ("shared", "cli", "relay", "edge", "helper", "server")
PLATFORMS = ("platform-shared", "platform-cli")
# Every script a job runs -> the groups that run it. An empty list: only a job that is named by hand, or none.
SCRIPTS = {
    "tools/ci/job.sh": (*reuse.CIRCLE_GROUPS, *PLATFORMS, "macos-root"),
    "tools/checks/verify-go-version.sh": ("policy",),
    "tools/checks/verify-unused-shared.sh": ("policy",),
    "tools/checks/check_layout.py": ("policy",),
    "tools/checks/check_domains.py": ("policy",),
    "tools/checks/check_doc_links.py": ("policy",),
    "tools/checks/check_doc_envvars.py": ("policy",),
    "tools/checks/check_duplicate_packages.py": ("policy",),
    "tools/checks/error_words.py": ("policy",),
    "tools/ci/options.py": reuse.CIRCLE_GROUPS,
    "tools/ci/shards.py": ("cli", "server", "e2e", "platform-cli"),
    "tools/ci/testwrapper.py": (*MODULE_GROUPS, *PLATFORMS, "e2e", "scim", "macos-root"),
    "tools/ci/gotest_json.py": (*MODULE_GROUPS, *PLATFORMS, "e2e", "scim", "macos-root", "skip-audit"),
    "tools/ci/pg-test-exec.sh": MODULE_GROUPS,
    "tools/ci/web-loading.mjs": ("console", "admin"),
    "tools/ci/web-images.sh": ("core-web",),
    "tools/ci/core-web-pages.mjs": ("core-web",),
    "tools/ci/web-visual-diff.mjs": (),
    "tools/ci/windows-test.sh": PLATFORMS,
    "tools/ci/skip_audit.py": ("skip-audit",),
    "tools/ci/skip-allowlist.txt": ("skip-audit",),
    "tools/ci/skip-baseline.txt": ("skip-audit",),
    "tools/dev/go-ensure.sh": (*MODULE_GROUPS, *PLATFORMS, "helper-two", "console", "admin", "e2e", "e2e-multi", "scim", "macos-root", "policy"),
    "tools/dev/dev-check.sh": (),
    "tools/dev/dev-check.mjs": (),
    "tools/ci/reuse.py": (),  # plans the run or reads its statuses: no job's input
    "tools/ci/changes.py": (),  # plans the run or reads its statuses: no job's input
    "tools/ci/gate.py": (),  # plans the run or reads its statuses: no job's input
    "tools/ci/flaky_issues.py": (),  # plans the run or reads its statuses: no job's input
    "tools/checks/verify-source-policy.sh": MODULE_GROUPS,
    "tools/checks/verify-lib.sh": MODULE_GROUPS,
    "tools/checks/verify-static-analysis.sh": MODULE_GROUPS,
    "tools/checks/check-shared-imports.sh": ("shared",),
    "tools/checks/verify-reproducible-builds.sh": ("server",),
    "tools/checks/verify-vulnerabilities.sh": ("server",),
    "tools/checks/verify-licenses.sh": ("server",),
    "tools/release/check-image-args.sh": ("core-web",),
    "tools/release/web-sourcemaps.sh": ("core-web", "helper-two"),
    "tools/release/release-rehearsal.sh": (),
    "tools/release/skew.sh": (),
    "server/tools/verify-dependencies.sh": ("server",),
    "server/tools/generate.sh": ("server",),
    "server/tools/verify-binary-sizes.sh": ("server",),
    "server/tools/check_server_core.py": ("server",),
    "cli/tools/verify-peer-dependencies.sh": ("cli",),
    "cli/tools/verify-container-image.sh": ("cli",),
    "cli/tools/verify-container-compose.sh": ("cli",),
    "cli/tools/root-tests.sh": ("cli", "macos-root"),
    "cli/tools/package-smoke.sh": ("package",),
    "cli/tools/package-smoke.ps1": ("package",),
    "cli/tools/build-release-asset.sh": ("package",),
    "cli/tools/windows-s4u-qualification.ps1": ("s4u",),
    "cli/tools/sign-release-assets.sh": ("helper",),
    "cli/tools/install.sh": ("e2e-multi",),
    "helper/deploy/build-pbh.sh": ("package",),
    "helper/deploy/test-one-machine.sh": ("helper",),
    "helper/deploy/test-two-machines.sh": ("helper-two",),
    "helper/deploy/test-selfhost-database.sh": ("policy",),
    "helper/deploy/test-selfhost-restore.sh": ("policy",),
    "server/ee/e2e/multi/run.sh": ("e2e-multi",),
    "server/ee/e2e/multi/point_installer.py": ("e2e-multi",),
    "server/ee/e2e/multi/multi_check.py": ("e2e-multi",),
    "console/tools/build-terminal-wasm.sh": ("console", "core-web", "helper-two"),
    "console/tools/build-environment-vault-wasm.sh": ("console", "core-web", "helper-two"),
    "app/tools/test-terminal-resize.sh": ("app",),
    "app/tools/build-libghostty-android.sh": ("app",),
    "app/tools/build-core.sh": ("app",),
    "app/tools/version-code.sh": (),  # the APK build calls it for a release tag only, never in test.yml
}
SCRIPT = re.compile(r"[\w./-]*[\w-]\.(?:sh|py|mjs|ps1)\b")
# The web apps' and the walk's own scripts are files of an area the group reads whole (or of e2e/, smoke's).
# tools/ci/job.sh is every Linux job's script, so its builds belong to the job that reaches them.
JOB_BUILDS = {"cmd/pbh": ("server",), "internal/browserterminal": ("edge",), "cmd/pb": ("policy",)}
OWN_TREES = ("console/tools/check-", "console/tools/run-", "console/tools/pages-stub", "admin/tools/", "packages/", "marketing/", "status/", "e2e/")


class Scripts(unittest.TestCase):
    def test_every_script_a_job_runs_is_in_its_key(self):
        head = sh("git", "rev-parse", "HEAD", cwd=ROOT).strip()
        cwd = os.getcwd()
        os.chdir(ROOT)
        self.addCleanup(os.chdir, cwd)
        for group in reuse.GROUPS:
            inputs = reuse.inputs_of(group, head)
            missing = [path for path, groups in SCRIPTS.items() if group in groups and path not in inputs]
            self.assertEqual(missing, [], group)

    def test_every_script_the_jobs_name_is_listed(self):
        tracked = sh("git", "ls-files", cwd=ROOT).split("\n")
        seen = [p for p, groups in SCRIPTS.items() if groups and p.endswith((".sh", ".ps1"))] + [".github/workflows/test.yml", ".github/actions/android-apk/action.yml"]
        for source in seen:
            text = "\n".join(line for line in Path(ROOT, source).read_text().split("\n") if not line.lstrip().startswith("#"))
            for name in SCRIPT.findall(text):
                tail = re.sub(r"^(\.*/)+", "", name)
                found = [p for p in tracked if p == tail or p.endswith("/" + tail)]
                if found and not any(p in SCRIPTS or p.startswith(OWN_TREES) for p in found):
                    self.fail(f"{source} names {name}: say in SCRIPTS which groups run it")

    def test_every_program_a_script_builds_is_in_the_key(self):
        """A `go build` or `go run` of a package outside SOURCES would leave that program's code out of the key."""
        head = sh("git", "rev-parse", "HEAD", cwd=ROOT).strip()
        cwd = os.getcwd()
        os.chdir(ROOT)
        self.addCleanup(os.chdir, cwd)
        packages = reuse.go_graph(head)[0]
        for script, groups in SCRIPTS.items():
            text = "\n".join(line for line in Path(ROOT, script).read_text().split("\n") if not line.lstrip().startswith("#"))
            text = text.replace("\\\n", " ")
            named = set(re.findall(r"github\.com/pinksaucepasta/paperboat/(shared/notices/gen)", text))
            for command in re.findall(r"\bgo (?:build|run|test -c)\b([^\n;&|)]*)", text):
                named |= set(re.findall(r"(?<![\w.])\./((?:cmd|tools|internal|ee)/[\w/-]*\w)", command))
            if script == "tools/ci/job.sh":
                self.assertEqual(named, set(JOB_BUILDS), "a build of job.sh: name its job in JOB_BUILDS")
            for package in named:
                candidates = [d for d in (package, *(f"{m}/{package}" for m in GO_MODULES)) if d in packages]
                for group in set(JOB_BUILDS[package] if script == "tools/ci/job.sh" else groups) - set(reuse.WIDE):
                    with self.subTest(script=script, package=package, group=group):
                        inputs = reuse.inputs_of(group, head)
                        self.assertTrue(any(all(f in inputs for f in packages[d] if not f.endswith("_test.go")) for d in candidates))


@unittest.skipUnless(os.environ.get("CIRCLECI") or os.environ.get("GITHUB_ACTIONS"), "needs Go and every module: CI")
class Closure(unittest.TestCase):
    """The import closure of reuse.py holds every file `go list -deps -test` compiles, for every module on every system a job uses."""

    def test_the_closure_holds_what_go_list_lists(self):
        cwd = os.getcwd()
        os.chdir(ROOT)
        self.addCleanup(os.chdir, cwd)
        head = sh("git", "rev-parse", "HEAD", cwd=ROOT).strip()
        env = {**os.environ, "GOTOOLCHAIN": "local", "PATH": sh(str(ROOT / "tools/dev/go-ensure.sh"), cwd=ROOT).strip() + os.pathsep + os.environ["PATH"]}
        targets = ("linux/amd64", "linux/arm64", "darwin/arm64", "windows/amd64", "windows/arm64", "android/arm64", "js/wasm")
        fields = "-json=Dir,Standard,DepOnly,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,EmbedFiles,TestEmbedFiles,XTestEmbedFiles"
        for module in reuse.GO:
            found = reuse.closure(head, (module,), ())[0]
            for target in targets:
                goos, goarch = target.split("/")
                out = subprocess.run(["go", "list", "-e", "-deps", "-test", "-tags", "e2e" + "test,pbe2efault,coreedition,traybundle,notices", fields, "./..."],
                                     cwd=ROOT / module, env={**env, "GOOS": goos, "GOARCH": goarch}, capture_output=True, text=True, check=True, timeout=600).stdout
                decoder, at, listed = json.JSONDecoder(), 0, set()
                while at < len(out.rstrip()):
                    package, at = decoder.raw_decode(out, len(out) - len(out[at:].lstrip()))
                    directory = os.path.relpath(package.get("Dir") or "/", ROOT)
                    if package.get("Standard") or directory.split("/")[0] not in reuse.GO:
                        continue
                    own = () if package.get("DepOnly") else ("TestGoFiles", "XTestGoFiles", "TestEmbedFiles", "XTestEmbedFiles")
                    names = [n for field in ("GoFiles", "CgoFiles", "EmbedFiles", *own) for n in package.get(field, [])]
                    listed |= {os.path.normpath(os.path.join(directory, n)) for n in names}
                with self.subTest(module=module, target=target):
                    self.assertTrue(listed, "go list found nothing")
                    self.assertEqual(sorted(f for f in listed if f.endswith(".go") and f not in found), [])


class OldPython(unittest.TestCase):
    def test_reuse_uses_nothing_python_3_8_lacks(self):
        """CircleCI's setup image plans the run with Python 3.8."""
        source = Path(reuse.__file__).read_text()
        module = ast.parse(source, feature_version=(3, 8))
        unions = [n.lineno for n in ast.walk(module) if isinstance(n, ast.BinOp) and isinstance(n.op, ast.BitOr)
                  and any(isinstance(side, (ast.Dict, ast.DictComp)) for side in (n.left, n.right))]
        self.assertEqual(unions, [], "dict | dict")
        self.assertEqual([n.attr for n in ast.walk(module) if isinstance(n, ast.Attribute) and n.attr in ("removeprefix", "removesuffix")], [])


class Documentation(unittest.TestCase):
    def test_only_a_group_that_runs_when_docs_change_reads_them(self):
        """A new reader of docs/ outside these puts its group into DOC_READERS."""
        out = sh("git", "grep", "-oE", "[\"'`](\\.\\./)+docs/", "--", "*.go", "*.ts", "*.tsx", "*.mjs", "*.py", "*.sh", "*.dart", cwd=ROOT)
        top = set()
        for line in out.splitlines():
            path, ref = line.split(":", 1)
            target = os.path.normpath(os.path.join(os.path.dirname(path), ref[1:]))
            if target == "docs" or target.startswith(("docs/", "..")):  # not a module's own docs/ folder
                top.add(path)
        readers = ("shared/", "cli/", "helper/", "server/ee/docs_test.go", "tools/", "marketing/tools/brand-assets.mjs")
        self.assertIn("server/ee/docs_test.go", top, "the search sees a known reader")
        self.assertEqual(sorted(p for p in top if not p.startswith(readers)), [])

    def test_no_other_file_names_the_documentation_site(self):
        """By path, by filepath.Join or by a Dockerfile COPY, in any tracked file but prose."""
        pattern = "docs/site|[\"']docs[\"'], *[\"']site[\"']|^ *(COPY|ADD) +(--[^ ]+ +)*(\\./)?docs"
        readers = ("shared/", "cli/", "helper/", "server/ee/docs_test.go", "marketing/tools/brand-assets.mjs",
                   "tools/checks/check_doc_links.py", "tools/checks/test_check_doc_links.py", "tools/ci/reuse.py", "tools/ci/test_reuse.py")
        found = sh("git", "grep", "-nIE", pattern, "--", ".", ":!docs", ":!*.md", ":!*.mdx", cwd=ROOT).splitlines()
        comment = "server/ee/e2e/e2e_member_removed_test.go:"  # it names a page in a comment
        self.assertEqual([line for line in found if not line.startswith(readers)
                          and not (line.startswith(comment) and line.split(":", 2)[2].lstrip().startswith("//"))], [])


class Table(unittest.TestCase):
    """The tables say what each group reads; these fail when the repository drifts from them."""

    def test_an_embedded_data_file_has_one_reader_its_package(self):
        """EMBEDDED drops a file from groups that do not compile its package: nothing else may read it (grep, scripts, workflows)."""
        for name, package in reuse.EMBEDDED.items():
            with self.subTest(name=name):
                base = name.rsplit("/", 1)[1]
                self.assertTrue(Path(ROOT, name).is_file())
                self.assertTrue(any(f"//go:embed {base}" in p.read_text() for p in Path(ROOT, package).glob("*.go")))
                readers = subprocess.run(["git", "grep", "-lF", base, "--", ".", ":!tools/checks/error_words.py", ":!tools/ci/reuse.py", ":!tools/ci/test_reuse.py"],
                                         cwd=ROOT, capture_output=True, text=True).stdout.split()
                self.assertEqual([r for r in readers if not r.endswith((".md", "errortext.go"))], [], f"{name} is read outside its package")

    def test_every_root_of_a_group_is_a_package_and_scim_reads_all_it_compiles(self):
        cwd = os.getcwd()
        os.chdir(ROOT)
        self.addCleanup(os.chdir, cwd)
        head = sh("git", "rev-parse", "HEAD", cwd=ROOT).strip()
        self.assertEqual(set(reuse.SOURCES) | set(reuse.WIDE), set(reuse.GROUPS))
        for group in reuse.SOURCES:
            with self.subTest(group=group):
                self.assertIsNotNone(reuse.compiled(group, head), "a root of SOURCES is not a package")
        found = reuse.closure(head, ("server/ee/teamidentity",), ())[0]
        self.assertEqual(sorted(found - reuse.inputs_of("scim", head)), [], "add it to ONLY")

    def test_the_go_modules_are_the_workspace(self):
        use = re.findall(r"^\s*\./(\w+)\s*$", (ROOT / "go.work").read_text(), re.M)
        self.assertEqual(set(use), GO_MODULES)

    def test_a_module_reads_no_other_module_it_does_not_declare(self):
        areas = "|".join(reuse.AREAS)
        for module in ("cli", "server", "relay", "edge", "helper", "shared", "console", "admin"):
            out = subprocess.run(["git", "grep", "-oE", rf"(\.\./+)+({areas})/[A-Za-z0-9_./-]*", "--", module, ":!*.md", ":!*.lock", ":!*node_modules*"],
                                 cwd=ROOT, capture_output=True, text=True).stdout
            read, paths = reuse.expand([module])
            found = (line.split(":", 1) for line in out.splitlines())
            outside = {ref for file, ref in found if not os.path.normpath(os.path.join(os.path.dirname(file), ref)).startswith(module + "/")}
            for ref in {re.sub(r"^(\.\./+)+", "", ref) for ref in outside}:
                with self.subTest(module=module, path=ref):
                    self.assertTrue(ref.split("/")[0] in read or any(ref.startswith(p) for p in paths),
                                    f"{module} reads {ref}: add it to EXTRA in tools/ci/reuse.py")

    def test_every_circleci_job_has_a_group(self):
        names = set(test_circle.jobs("test")[0]) - {"gate"}
        self.assertEqual(names - set(reuse.JOB_GROUP), set(), "a job without a group never reuses a result: add it to GROUPS")
        self.assertEqual({j for g, (_, jobs) in reuse.GROUPS.items() for j in jobs if g in ("shared", "cli", "relay", "edge", "helper", "helper-two", "server",
                                                                                              "console", "admin", "smoke", "policy", "e2e", "e2e-multi",
                                                                                              "skip-audit")} - names, set(), "a group names a job the workflow does not run")

    def test_the_github_job_names_are_the_ones_the_groups_name(self):
        import yaml
        jobs = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        self.assertEqual(jobs["platform"]["name"], "${{ matrix.name }}")
        self.assertEqual(jobs["package"]["name"], "package ${{ matrix.target }}")
        self.assertEqual(jobs["s4u"]["name"], reuse.GROUPS["s4u"][1][0])
        self.assertEqual(jobs["macos-root"]["name"], reuse.GROUPS["macos-root"][1][0])
        self.assertEqual(reuse.GROUPS["platform-cli"][1], [f"cli {n}/2 on {os}" for os in reuse.OSES for n in (1, 2)])
        self.assertEqual(jobs["macos-root"]["runs-on"], reuse.OSES[0])
        macs = [c for c in reuse.PLATFORM if c["os"] == reuse.OSES[0]] + [t for t, on in reuse.PACKAGES.items() if on == reuse.OSES[0]] + ["macos-root"]
        self.assertEqual(len(macs), 5, "GitHub runs five Mac jobs at once")
        self.assertEqual(reuse.GROUPS["package"][1], [f"package {t}" for t in reuse.PACKAGES])

    def test_the_package_jobs_retry_the_module_download_and_nothing_else(self):
        import yaml
        steps = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]["package"]["steps"]
        names = [step.get("name") for step in steps]
        download = steps[names.index("Download the Go modules")]
        self.assertLess(names.index("Download the Go modules"), names.index("Build and smoke test the package"))
        self.assertTrue("for attempt in 1 2 3" in download["run"] and "go mod download && exit 0" in download["run"] and download["run"].rstrip().endswith("exit 1"))
        self.assertTrue(all("attempt" not in step.get("run", "") for step in steps if step is not download), "build and smoke steps are not retried")

    def test_a_narrowed_circleci_run_never_reports_a_full_job_name(self):
        import yaml
        narrow = yaml.safe_load((ROOT / ".circleci/continue.yml").read_text())["workflows"]["narrow"]["jobs"][0]["ci"]["name"]
        self.assertTrue(narrow.startswith("narrow-"), narrow)


KEYS = {group: f"{n:064x}" for n, group in enumerate(reuse.GROUPS)}


class Plan(unittest.TestCase):
    def test_every_group_with_a_donor_is_reused(self):
        plan = reuse.github_plan(KEYS, find=lambda group, key: "a" * 40)
        self.assertEqual(json.loads(plan["platform"]), {"include": []})
        self.assertEqual((plan["run_platform"], plan["run_s4u"], plan["run_macos_root"], plan["run_package"]), ("false",) * 4)
        self.assertEqual(plan["run_app"], "false")
        self.assertEqual(plan["reused"], "platform-shared,platform-cli,s4u,macos-root,package,app")

    def test_a_cli_only_donor_gap_runs_the_cli_cells_and_nothing_else(self):
        plan = reuse.github_plan(KEYS, find=lambda group, key: None if group in ("platform-cli", "package") else "a" * 40)
        self.assertEqual({(c["os"], c["module"]) for c in json.loads(plan["platform"])["include"]}, {(os, "cli") for os in reuse.OSES})
        self.assertEqual(len(json.loads(plan["platform"])["include"]), 2 * len(reuse.OSES))
        self.assertEqual((plan["run_s4u"], plan["run_macos_root"], plan["run_package"]), ("false", "false", "true"))
        self.assertEqual(len(json.loads(plan["package"])["include"]), len(reuse.PACKAGES))

    def test_a_dispatched_run_reuses_nothing_and_a_package_shard_leaves_shared_out(self):
        never = lambda *args: self.fail("a dispatched run looks nothing up")
        plan = reuse.github_plan(KEYS, dispatch=True, shared=False, find=never)  # a whole-suite dispatch has keys to record and still reuses nothing
        self.assertEqual({c["module"] for c in json.loads(plan["platform"])["include"]}, {"cli"})
        self.assertEqual((plan["run_s4u"], plan["run_macos_root"], plan["run_package"], plan["reused"]), ("false", "false", "false", ""))


class ByHand(unittest.TestCase):
    def test_platform_runs_every_macos_and_windows_job_and_nothing_else(self):
        plan = reuse.github_plan({}, dispatch=True, job="platform")
        self.assertEqual(json.loads(plan["platform"])["include"], reuse.PLATFORM)
        self.assertEqual({k for k, v in plan.items() if k.startswith("run_") and v == "true"}, {"run_platform", "run_s4u", "run_macos_root", "run_package"})

    def test_packages_named_by_hand_are_tested_once_on_each_system(self):
        plan = reuse.github_plan({}, dispatch=True, packages="./tools")
        names = [cell["name"] for cell in json.loads(plan["platform"])["include"]]
        self.assertEqual(sorted(names), sorted(f"{module} on {os}" for module in ("cli", "shared") for os in reuse.OSES))


class Linux(unittest.TestCase):
    """The Linux jobs in test.yml, when GitHub's machines run them."""

    def names(self, **options):
        plan = reuse.github_plan(KEYS, **{"find": lambda group, key: None, "linux": True, **options})
        return [cell["name"] for cell in json.loads(plan["linux"])["include"]], [k for k, v in plan.items() if k.startswith("run_") and v == "true"]

    def test_every_job_runs_in_order_unless_its_group_is_reused_or_circleci_has_them(self):
        self.assertEqual(self.names()[0], reuse.LINUX_JOBS)
        self.assertEqual(self.names(dispatch=True, find=lambda *args: self.fail("looks nothing up"))[0], reuse.LINUX_JOBS)
        self.assertEqual(self.names(find=lambda group, key: None if group == "relay" else "a" * 40), (["relay"], ["run_linux"]))
        names, runs = self.names(linux=False)
        self.assertEqual((names, {"run_linux", "run_skip_audit"} & set(runs)), ([], set()))

    def test_a_change_no_code_test_reads_runs_policy_alone(self):
        names, runs = self.names(skip=True)
        self.assertEqual((names, "run_skip_audit" in runs), (["policy"], False))

    def test_a_job_by_hand_runs_alone_and_never_under_a_full_jobs_name(self):
        self.assertEqual(self.names(job="relay", linux=False, dispatch=True), (["narrow-relay"], ["run_linux"]))


class Handover(unittest.TestCase):
    """The keys are made once and handed to the jobs: a job only looks its key up."""

    def test_keys_survive_the_handover_and_a_malformed_entry_is_dropped(self):
        self.assertEqual(reuse.decode(reuse.encode(KEYS)), KEYS)
        text = f"cli={KEYS['cli']},nope={KEYS['relay']},relay=short,edge,e2e={KEYS['e2e'].upper()}"
        self.assertEqual(reuse.decode(text), {"cli": KEYS["cli"]})
        self.assertEqual((reuse.decode(""), reuse.decode(None)), ({}, {}))

    def hit(self, job, keys, ls_remote):
        calls = []

        def git(*args):
            calls.append(args)
            return ls_remote(*args)
        real, env = reuse.git, os.environ.get("REUSE_KEYS")
        reuse.git = git
        os.environ["REUSE_KEYS"] = keys
        try:
            return reuse.main(["hit", job]), calls
        finally:
            reuse.git = real
            os.environ.pop("REUSE_KEYS") if env is None else os.environ.__setitem__("REUSE_KEYS", env)

    def test_a_job_looks_its_key_up_without_computing_one(self):
        def fail(*args, **kwargs):
            raise AssertionError("a job must not compute keys")
        real = reuse.key, reuse.compiled
        reuse.key = reuse.compiled = fail
        try:
            ref = f"refs/ci-green/relay/{KEYS['relay']}"
            code, calls = self.hit("relay", reuse.encode(KEYS), lambda *args: f"{'a' * 40}\t{ref}\n")
            self.assertEqual((code, calls), (0, [("ls-remote", "origin", ref)]))
            self.assertEqual(self.hit("relay", reuse.encode(KEYS), lambda *args: "")[0], 1)  # no green ref: run
        finally:
            reuse.key, reuse.compiled = real

    def test_a_job_without_a_plan_runs_and_asks_git_nothing(self):
        for keys in ("", "garbage", f"cli={KEYS['cli']}"):  # nothing, unreadable, or no key for this job's group
            code, calls = self.hit("relay", keys, lambda *args: self.fail("no lookup without a key"))
            self.assertEqual((code, calls), (1, []), keys)

    def test_plan_prints_every_group_once_and_the_workflows_hand_it_over(self):
        import yaml
        printed = reuse.encode(reuse.plan_keys("HEAD", ["policy", "smoke"]))
        self.assertEqual(set(reuse.decode(printed)), {"policy", "smoke"})
        config, continued = (yaml.safe_load((ROOT / f".circleci/{n}.yml").read_text()) for n in ("config", "continue"))
        self.assertIn("reuse_keys", continued["parameters"])
        self.assertEqual(continued["parameters"]["reuse_keys"]["default"], "", "no keys: every job runs")
        setup = (ROOT / ".circleci/config.yml").read_text()
        self.assertTrue("reuse.py plan" in setup and '"reuse_keys"' in setup and "|| keys=" in setup, "setup makes the keys once and fails open")
        step = next(s["run"] for s in continued["jobs"]["ci"]["steps"] if isinstance(s, dict) and s.get("run", {}).get("name", "").startswith("reuse"))
        self.assertEqual(step["environment"]["REUSE_KEYS"], "<< pipeline.parameters.reuse_keys >>")
        github = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        self.assertEqual(github["changes"]["outputs"]["keys"], "${{ steps.reuse.outputs.keys }}")
        record = next(s for s in github["ci"]["steps"] if "reuse.py record" in s.get("run", ""))
        self.assertEqual(record["env"]["REUSE_KEYS"], "${{ needs.changes.outputs.keys }}")


class Loud(unittest.TestCase):
    """A recording that cannot happen is on the run page."""

    def run_main(self, argv, keys):
        import contextlib, io
        real = os.environ.get("REUSE_KEYS")
        os.environ["REUSE_KEYS"] = keys
        out, err = io.StringIO(), io.StringIO()
        try:
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = reuse.main(argv)
        finally:
            os.environ.pop("REUSE_KEYS") if real is None else os.environ.__setitem__("REUSE_KEYS", real)
        return code, out.getvalue(), err.getvalue()

    def test_a_record_without_keys_fails_and_warns(self):
        code, out, err = self.run_main(["record", "--repo", "o/r", "--sha", "HEAD", "--run-id", "1"], "")
        self.assertEqual(code, 1)
        self.assertIn("::warning::ci reuse: record: no reuse keys", out)

    def test_the_log_says_which_job_kept_a_group_from_being_recorded(self):
        circle = {"statuses": [{"context": f"ci/circleci: {j}", "state": "success"} for j in reuse.GROUPS["cli"][1] if j != "cli-shard-3"]}
        fetch = lambda path: json.dumps(circle if path.endswith("/status?per_page=100") else {"check_runs": []} if "check-runs" in path else {"jobs": []})
        import contextlib, io
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            recorded, failed = reuse.record("o/r", "HEAD", "1", KEYS, fetch, lambda *args: "")
        self.assertEqual((recorded, failed), ([], []))
        self.assertIn("cli not recorded, not green: cli-shard-3=missing", out.getvalue())

    def test_a_failed_push_is_a_warning_and_a_failed_record(self):
        circle = {"statuses": [{"context": "ci/circleci: relay", "state": "success"}]}
        fetch = lambda path: json.dumps(circle if path.endswith("/status?per_page=100") else {"check_runs": []} if "check-runs" in path else {"jobs": []})

        def run(*args):
            if args[0] == "push":
                raise subprocess.CalledProcessError(1, args)
            return ""
        import contextlib, io
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            self.assertEqual(reuse.record("o/r", "HEAD", "1", KEYS, fetch, run), ([], ["relay"]))
        self.assertIn("::warning::ci reuse: could not record relay", out.getvalue())

    def test_a_whole_suite_dispatch_is_a_verdict_and_a_narrowed_one_is_not(self):
        import yaml
        jobs = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        verdict = jobs["ci"]["if"]
        for needed in ("github.event_name == 'push'", "inputs.job == ''", "inputs.packages == ''", "inputs.run == ''", "inputs.count == '1'", "!inputs.norace", "inputs.shared"):
            self.assertIn(needed, verdict)
        reuse = next(step for step in jobs["changes"]["steps"] if step.get("id") == "reuse")
        for narrowed in ("inputs.job != ''", "inputs.packages != ''", "inputs.run != ''", "inputs.count != '1'", "inputs.norace", "!inputs.shared"):
            self.assertIn(narrowed, reuse["env"]["NO_KEYS"])  # the same cases, so no keys are made for a run nobody records
        self.assertTrue(reuse["env"]["NO_KEYS"].startswith("${{ !inputs.nightly && "), "a night started by hand is a whole run: event_name is workflow_dispatch in it")
        step = next(step for step in jobs["linux"]["steps"] if "OPTIONS" in step.get("env", {}))
        self.assertEqual(step["env"]["OPTIONS"], "${{ inputs.job != '' && inputs.options || '' }}", "options never narrow a whole run")

    def test_the_night_runs_every_linux_job_here_whatever_the_variable_says_and_a_retry_makes_it_red(self):
        import yaml
        read = lambda name: yaml.safe_load((ROOT / f".github/workflows/{name}.yml").read_text())["jobs"]
        step = next(step for step in read("test")["changes"]["steps"] if step.get("id") == "reuse")
        self.assertEqual(step["env"]["LINUX"], "${{ (inputs.nightly || vars.LINUX_TESTS != 'circleci') && '--linux' || '' }}")
        self.assertIn("inputs.nightly ||", step["env"]["DISPATCH"], "nothing is reused at night")
        night = read("nightly")
        self.assertNotIn("LINUX_TESTS", json.dumps(night))
        self.assertTrue(night["tests"]["with"]["nightly"])
        self.assertEqual(night["flaky"]["if"], "${{ !cancelled() }}")
        self.assertTrue(night["flaky"]["steps"][-1]["run"].rstrip().endswith("exit 1"))
        self.assertLessEqual({"tests", "flaky"}, set(night["notify-main-red"]["needs"]))

    def test_who_runs_linux_is_decided_once_and_the_audit_needs_every_linux_job(self):
        import yaml
        jobs = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        self.assertEqual([name for name, job in jobs.items() if "vars.LINUX_TESTS" in json.dumps(job)], ["changes"])
        self.assertIn("(needs.linux.result == 'success' || needs.linux.result == 'skipped')", jobs["skip-audit"]["if"])


class Record(unittest.TestCase):
    def test_a_group_is_recorded_only_when_every_one_of_its_jobs_is_green(self):
        circle = {"statuses": [{"context": f"ci/circleci: {j}", "state": "success"} for j in reuse.GROUPS["cli"][1] if j != "cli-shard-3"] +
                  [{"context": "ci/circleci: relay", "state": "success"}, {"context": "ci/circleci: shared", "state": "failure"}]}
        jobs = {"jobs": [{"name": "Windows logged-out S4U", "conclusion": "success"}, {"name": "cli root on macOS", "conclusion": "skipped"}]}

        def fetch(path):
            return json.dumps(circle if path.endswith("/status?per_page=100") else {"check_runs": []} if "check-runs" in path else jobs)

        pushed, run_refs = [], []

        def run(*args):
            if args[0] == "ls-remote":
                return ""
            pushed.append(args[2].split(":")[1].split("/")[2])
            run_refs.append(args[2])
            return ""
        self.assertEqual(reuse.record("o/r", "HEAD", "1", KEYS, fetch, run), (["relay", "s4u"], []))
        self.assertEqual(reuse.record("o/r", "HEAD", "1", {}, fetch, run), ([], []), "no keys, nothing recorded")
        self.assertEqual(pushed, ["relay", "s4u"])
        self.assertEqual(run_refs, [f"HEAD:refs/ci-green/relay/{KEYS['relay']}", f"HEAD:refs/ci-green/s4u/{KEYS['s4u']}"])

    def test_a_job_github_skipped_does_not_hide_circlecis_result(self):
        def fetch(path):
            return json.dumps({"statuses": [{"context": "ci/circleci: skip-audit", "state": "success"}]} if path.endswith("/status?per_page=100") else
                              {"check_runs": []} if "check-runs" in path else {"jobs": [{"name": "skip-audit", "conclusion": "skipped"}]})
        self.assertEqual(reuse.record("o/r", "HEAD", "1", KEYS, fetch, lambda *args: ""), (["skip-audit"], []))


if __name__ == "__main__":
    unittest.main()
