import json, os, re, subprocess, sys, tempfile, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_reuse

ROOT = Path(__file__).resolve().parent.parent
ALL = set(ci_reuse.GROUPS) - set(ci_reuse.ONLY)
GO_MODULES = set(ci_reuse.GO)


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


class Keys(unittest.TestCase):
    """Which groups a change reruns, on a tree shaped like this repository (the real go.mod files give the module graph)."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        sh("git", "init", "-q", cwd=self.dir.name)
        files = {f"{a}/file.txt": "1" for a in ci_reuse.AREAS} | {"tools/x.sh": "1", "go.work": "1", "package.json": "1", "bun.lock": "1", "turbo.json": "1", "CHECKLIST.md": "1", "WHITEBOARD.md": "1",
                                                                   "server/docs/openapi.json": "1", "helper/deploy/install.sh": "1",
                                                                   "server/internal/httpapi/operator_handlers.go": "1"} | {f"{d}/a_test.go": "1" for d in (
            "cli/cmd/pb", "cli/internal/browserterminal", "shared", "relay", "relay/selfhost", "server", "edge")}
        files |= {f"{m}/go.mod": subprocess.run(["git", "show", f"HEAD:{m}/go.mod"], cwd=ROOT, capture_output=True, text=True, check=True).stdout for m in GO_MODULES}
        self.cwd = os.getcwd()
        os.chdir(self.dir.name)
        self.addCleanup(os.chdir, self.cwd)
        self.base = commit(self.dir.name, files)

    def changed(self, path):
        commit(self.dir.name, {path: "2"})
        return {g for g in ALL if ci_reuse.key(g, "HEAD") != ci_reuse.key(g, self.base)}

    CLI_READERS = {"cli", "core-web", "edge", "console", "policy", "smoke", "e2e", "e2e-multi", "skip-audit", "platform-cli", "s4u", "macos-root", "package", "mobile"}
    CLI_TESTERS = {"cli", "policy", "skip-audit", "platform-cli", "s4u", "macos-root", "mobile"}

    def test_a_cli_change_reruns_what_reads_cli_and_nothing_else(self):
        for path in ("cli/file.txt", "cli/cmd/pb/new.go", "cli/cmd/pb/testdata/a_test.golden"):
            with self.subTest(path=path):  # smoke reads one cli Go file (PACKAGE_KEYS), every other file of cli it reads whole
                self.assertEqual(self.changed(path), self.CLI_READERS - ({"smoke"} if path.endswith(".go") else set()))
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_a_cli_source_change_reruns_policy_which_runs_the_repository_wide_checks_such_as_error_words(self):
        self.assertIn("policy", self.changed("cli/cmd/pb/new.go"))
        self.assertNotIn("shared", self.changed("relay/new.go"))  # shared no longer reads other modules' strings: policy does

    def test_a_cli_test_file_reruns_the_groups_that_run_cli_tests_and_not_the_ones_that_only_build_it(self):
        for path in ("cli/cmd/pb/a_test.go", "cli/cmd/pb/new_test.go"):  # edited, and added
            with self.subTest(path=path):
                self.assertEqual(self.changed(path), self.CLI_TESTERS)  # not e2e, e2e-multi, smoke, package, edge, console
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_edge_builds_the_browser_terminal_drain_test_binary_in_cli(self):
        self.assertEqual(self.changed("cli/internal/browserterminal/a_test.go"), self.CLI_TESTERS | {"edge"})

    def test_a_test_file_of_another_module_reruns_only_the_groups_that_run_that_module_tests(self):
        for path, readers in (("shared/a_test.go", {"shared", "platform-shared", "policy", "skip-audit"}),
                              ("server/a_test.go", {"server", "e2e", "e2e-multi", "policy", "skip-audit"}),
                              ("relay/a_test.go", {"relay", "policy", "skip-audit"}),
                              ("relay/selfhost/a_test.go", {"relay", "e2e", "policy", "skip-audit"}),  # e2e builds relay's selfhost test binary
                              ("edge/a_test.go", {"edge", "policy", "skip-audit"})):
            with self.subTest(path=path):
                self.assertEqual(self.changed(path), readers)
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_mobile_reads_mobile_cli_console_and_shared_and_not_the_server(self):
        # console: the workflow's device icon check runs the console against a stub
        for path, reruns in (("mobile/file.txt", True), ("cli/file.txt", True), ("shared/file.txt", True), ("cli/cmd/pb/a_test.go", True),
                             ("console/file.txt", True), ("server/file.txt", False), ("server/a_test.go", False)):
            with self.subTest(path=path):
                self.assertEqual("mobile" in self.changed(path), reruns)
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_a_workflow_that_ran_a_group_itself_records_it_once(self):
        pushed, mark_key = [], ci_reuse.key("mobile")

        def run(*args):
            pushed.append(args) if args[0] == "push" else None
            return f"{'a' * 40}\t{pushed[0][2].split(':')[1]}\n" if pushed and args[0] == "ls-remote" else ""
        self.assertTrue(ci_reuse.mark("mobile", "HEAD", mark_key, run))
        self.assertEqual(pushed[0][2], f"HEAD:refs/ci-green/mobile/{mark_key}")
        self.assertFalse(ci_reuse.mark("mobile", "HEAD", mark_key, run))
        self.assertEqual(len(pushed), 1)

    def test_a_shared_change_reruns_every_group_that_imports_it(self):
        self.assertEqual(self.changed("shared/file.txt"), ALL - {"admin"})  # admin reads no Go module

    def test_a_relay_change_reaches_cli_edge_helper_and_through_them_the_rest(self):
        self.assertEqual(self.changed("relay/file.txt"), ALL - {"shared", "platform-shared", "admin"})

    def test_a_server_change_reruns_server_and_the_e2e_but_not_the_modules_that_read_only_its_documents(self):
        self.assertEqual(self.changed("server/file.txt"), {"server", "core-web", "policy", "e2e", "e2e-multi", "skip-audit"})

    def test_a_group_with_a_whole_input_of_its_own_runs_only_when_that_changes(self):
        before = ci_reuse.key("scim")
        for path, reruns in (("server/ee/teamidentity/scim.go", True), ("server/internal/teams/x.go", True), ("shared/policy/x.go", True), ("tools/ci-job.sh", True), ("server/ee/routes/x.go", False), ("tools/x.sh", False), ("cli/file.txt", False)):
            with self.subTest(path=path):
                commit(self.dir.name, {path: "2"})
                self.assertEqual(ci_reuse.key("scim") != before, reruns)
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_the_server_documents_are_an_input_of_cli_console_and_admin(self):
        self.assertEqual(self.changed("server/docs/openapi.json"),
                         {"server", "cli", "console", "admin", "core-web", "policy", "smoke", "e2e", "e2e-multi", "skip-audit", "edge", "platform-cli", "s4u", "macos-root", "package", "mobile"})

    def test_every_path_a_module_reads_outside_its_dependencies_reruns_that_module(self):
        """Dropping an EXTRA entry (a path another area's tests or builds read) must fail here."""
        for module, extras in ci_reuse.EXTRA.items():
            for extra in (e for e in extras if "/" in e):
                with self.subTest(module=module, extra=extra):
                    path = extra if "." in extra.rsplit("/", 1)[1] else extra + "/file.txt"
                    commit(self.dir.name, {path: str(len(path)) + "x"})
                    self.assertNotEqual(ci_reuse.key(module, "HEAD"), ci_reuse.key(module, self.base))
                    sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_the_shared_web_package_and_the_workspace_files_rerun_both_apps_and_no_go_group(self):
        for path in ("packages/file.txt", "packages/ui/components/x.tsx", "package.json", "bun.lock", "turbo.json"):
            with self.subTest(path=path):
                self.assertEqual(self.changed(path), {"console", "admin", "core-web", "mobile", "policy"})  # mobile: its device icon check runs the console
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_smoke_reads_cli_shared_and_the_checklist(self):
        for path in ("cli/file.txt", "shared/file.txt", "CHECKLIST.md"):
            with self.subTest(path=path):
                self.assertIn("smoke", self.changed(path))
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_anything_outside_the_module_directories_reruns_everything(self):
        for path in ("tools/x.sh", "go.work", ".go-version", ".circleci/continue.yml"):
            with self.subTest(path=path):
                self.assertEqual(self.changed(path), ALL)

    def test_only_policy_and_smoke_read_the_trackers_and_only_policy_marketing(self):
        for path, readers in (("CHECKLIST.md", {"policy", "smoke"}), ("WHITEBOARD.md", {"policy", "smoke"}), ("marketing/file.txt", {"policy"}),
                              ("mobile/file.txt", {"policy", "mobile"})):
            with self.subTest(path=path):
                self.assertEqual(self.changed(path), readers)
                sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_the_server_and_policy_keys_change_every_week_and_the_others_do_not(self):
        import datetime
        before = {g: ci_reuse.key(g, self.base) for g in ALL}
        real = ci_reuse.datetime.date
        class Later(real):
            @classmethod
            def today(cls):
                return real.today() + datetime.timedelta(days=7)
        ci_reuse.datetime.date = Later
        try:
            self.assertEqual({g for g in ALL if ci_reuse.key(g, self.base) != before[g]}, set(ci_reuse.WEEKLY))
        finally:
            ci_reuse.datetime.date = real

    def test_the_same_tree_gives_the_same_key_and_groups_differ(self):
        self.assertEqual(ci_reuse.key("cli", self.base), ci_reuse.key("cli", self.base))
        self.assertEqual(len({ci_reuse.key(g, self.base) for g in ALL}), len(ALL))


def go_tree(repo):
    """A tiny workspace with every package a PACKAGE_KEYS build lists, so `go list` runs for real (no third-party module, no network)."""
    names = {m: f"github.com/pinksaucepasta/paperboat/{m}" for m in ci_reuse.GO}
    files = {"go.work": "go 1.21\n\nuse (\n" + "".join(f"\t./{m}\n" for m in ci_reuse.GO) + ")\n", "tools/x.sh": "1", "CHECKLIST.md": "1"}
    for m, name in names.items():
        requires = "".join(f"require {names[d]} v0.0.0\n" for d in {"cli": ("shared", "relay"), "edge": ("shared",)}.get(m, ()))
        files[f"{m}/go.mod"] = f"module {name}\n\ngo 1.21\n\n{requires}"
    for build in (b for builds, _, _ in ci_reuse.PACKAGE_KEYS.values() for b in builds):
        for package in build.packages:
            files[f"{build.dir}/{package[2:]}/main.go"] = "package main\n\nfunc main() {}\n"
    imports = lambda *packages: "package main\n\nimport (\n" + "".join(f'\t_ "{names[p.split("/")[0]]}/{p.split("/", 1)[1]}"\n' for p in packages) + ")\n\nfunc main() {}\n"
    files |= {"cli/cmd/pb/main.go": imports("cli/internal/core", "shared/lib", "shared/redact"), "cli/mobile/main.go": imports("shared/lib", "shared/redact"),
              "shared/redact/redact.go": 'package redact\n\nimport _ "embed"\n\n//go:embed errorwords.txt\nvar Words string\n', "shared/redact/errorwords.txt": "1",
              "cli/cmd/browserterminal-wasm/main.go": imports("shared/lib"), "cli/internal/browserterminal/main.go": imports("shared/lib"), "cli/cmd/pb/ssh_command.go": "package main\n",
              "cli/internal/core/core.go": 'package core\n\nimport _ "embed"\n\n//go:embed embed.txt\nvar Text string\n', "cli/internal/core/embed.txt": "1",
              "cli/internal/unused/unused.go": "package unused\n", "shared/lib/lib.go": "package lib\n",
              "cli/cmd/pb/a_test.go": "package main\n", "cli/mobile/a_test.go": "package main\n"}
    for name, text in files.items():
        Path(repo, name).parent.mkdir(parents=True, exist_ok=True)
        Path(repo, name).write_text(text)


class PackageKeys(unittest.TestCase):
    """Binary-only groups are keyed by the Go source their builds compile; `go list` runs on a real tiny workspace."""
    CLI_TESTERS = {"cli", "policy", "skip-audit", "platform-cli", "s4u", "macos-root"}
    BINARY_ONLY = {"e2e", "e2e-multi", "smoke", "package", "edge", "console", "mobile"}

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        sh("git", "init", "-q", cwd=self.dir.name)
        go_tree(self.dir.name)
        self.cwd = os.getcwd()
        os.chdir(self.dir.name)
        self.addCleanup(os.chdir, self.cwd)
        sh("git", "add", "-A", cwd=self.dir.name)
        sh("git", "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-qm", "base", cwd=self.dir.name)
        self.base = sh("git", "rev-parse", "HEAD", cwd=self.dir.name).strip()

    def changed(self, path, text="2"):
        commit(self.dir.name, {path: text})
        return {g for g in ci_reuse.GROUPS if ci_reuse.key(g, "HEAD") != ci_reuse.key(g, self.base)}

    def test_the_listing_works_here(self):
        self.assertIsNotNone(ci_reuse.compiled("package", self.base), "go list failed on the fixture")

    def test_a_change_in_cli_mobile_only_reruns_mobile_and_the_cli_tests(self):
        for path in ("cli/mobile/main.go", "cli/mobile/new.go"):  # edited and added, non-test
            self.assertEqual(self.changed(path, "package main\n\nfunc main() { _ = 1 }\n"), self.CLI_TESTERS | {"mobile"}, path)
            sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_cli_test_only_changes_rerun_the_groups_that_run_those_tests(self):
        self.assertEqual(self.changed("cli/cmd/pb/a_test.go", "package main\n\nvar x = 1\n"), self.CLI_TESTERS)
        sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        self.assertEqual(self.changed("cli/mobile/a_test.go", "package main\n\nvar x = 1\n"), self.CLI_TESTERS | {"mobile"})  # the Go core's tests are the mobile group's

    def test_a_package_pb_imports_reruns_the_groups_that_build_pb(self):
        changed = self.changed("cli/internal/core/core.go", "package core\n\nvar Text = \"x\"\n")
        self.assertEqual(changed, self.CLI_TESTERS | {"e2e", "e2e-multi", "package"})  # not smoke (no build), console, edge or mobile (they do not build pb)

    def test_a_package_that_two_builds_import_reruns_both(self):
        changed = self.changed("shared/lib/lib.go", "package lib\n\nvar X = 1\n")
        self.assertTrue({"e2e", "e2e-multi", "package", "console", "edge", "mobile"} <= changed, changed)

    def test_an_embed_file_of_a_pb_package_reruns_what_builds_pb(self):
        self.assertTrue({"e2e", "e2e-multi", "package"} <= self.changed("cli/internal/core/embed.txt"))

    def test_the_error_word_list_reruns_every_group_that_compiles_redact_and_not_smoke_or_the_console(self):
        # every module's tests and the builds of pb and the mobile core link shared/redact; smoke reads one Go file and the console builds only the WASM
        # (the fixture's relay, helper and server go.mod do not require shared, which the real ones do: they are not in this set here)
        self.assertEqual(self.changed("shared/redact/errorwords.txt"), (ALL | {"scim"}) - {"smoke", "console", "admin", "core-web", "relay", "helper", "server"})
        sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        self.assertEqual(self.changed("shared/lib/data.txt") & {"smoke", "console"}, {"smoke", "console"})  # any other shared data file reruns both

    def test_the_file_smoke_reads_reruns_smoke_and_a_package_nobody_builds_reruns_no_binary_group(self):
        self.assertIn("smoke", self.changed("cli/cmd/pb/ssh_command.go", "package main\n\nvar x = 1\n"))
        sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        self.assertEqual(self.changed("cli/internal/unused/unused.go", "package unused\n\nvar X = 1\n") & self.BINARY_ONLY, set())

    def test_the_go_files_the_console_tests_read_rerun_the_console(self):
        read = ci_reuse.PACKAGE_KEYS["console"][1]
        self.assertEqual([path for path in read if not (ROOT / path).is_file()], [], "a file that moved")
        for path, package in (("cli/cmd/pb/service_target.go", "main"), ("cli/internal/agentskill/agentskill.go", "agentskill"),
                              ("shared/mcpcatalog/links.go", "mcpcatalog")):
            self.assertIn("console", self.changed(path, f"package {package}\n"), path)
            sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)

    def test_a_listing_that_fails_keys_the_group_by_module(self):
        real = ci_reuse.go_list
        ci_reuse.go_list = lambda *args: (_ for _ in ()).throw(ValueError("go list failed"))
        ci_reuse.compiled.cache_clear()
        self.addCleanup(ci_reuse.compiled.cache_clear)
        self.addCleanup(setattr, ci_reuse, "go_list", real)
        self.assertEqual(self.changed("cli/internal/unused/unused.go", "package unused\n\nvar X = 1\n"),  # like before: everything that reads cli
                         {"cli", "core-web", "edge", "console", "policy", "e2e", "e2e-multi", "skip-audit", "platform-cli", "s4u", "macos-root", "package", "mobile"})  # not smoke: it lists no build
        sh("git", "reset", "-q", "--hard", self.base, cwd=self.dir.name)
        self.assertEqual(self.changed("cli/mobile/a_test.go", "package main\n\nvar x = 1\n"), self.CLI_TESTERS | {"mobile"})  # tests: the groups that run them (mobile reads cli's)


class Table(unittest.TestCase):
    """The table says what each module reads; these fail when the repository drifts from it."""

    def test_an_embedded_data_file_has_one_reader_its_package(self):
        """EMBEDDED drops a file from groups that do not compile its package: nothing else may read it (grep, scripts, workflows)."""
        for name, package in ci_reuse.EMBEDDED.items():
            with self.subTest(name=name):
                base = name.rsplit("/", 1)[1]
                self.assertTrue(Path(ROOT, name).is_file())
                self.assertTrue(any(f"//go:embed {base}" in p.read_text() for p in Path(ROOT, package).glob("*.go")))
                readers = subprocess.run(["git", "grep", "-lF", base, "--", ".", ":!tools/error-words.py", ":!tools/ci_reuse.py", ":!tools/test_ci_reuse.py"],
                                         cwd=ROOT, capture_output=True, text=True).stdout.split()
                self.assertEqual([r for r in readers if not r.endswith((".md", "errortext.go"))], [], f"{name} is read outside its package")

    def test_a_module_group_keeps_its_own_tests_and_no_test_entry_names_a_stranger(self):
        for module in GO_MODULES:
            self.assertIn(module, ci_reuse.TESTS[module], f"the {module} group runs {module}'s tests")
        for group, entries in ci_reuse.TESTS.items():
            self.assertIn(group, ci_reuse.GROUPS)
            for entry in entries:
                self.assertIn(entry.split("/")[0], ci_reuse.AREAS, f"{group}: {entry} is not an area")

    def test_every_package_a_group_builds_exists(self):
        for group, (builds, files, _) in ci_reuse.PACKAGE_KEYS.items():
            self.assertIn(group, ci_reuse.GROUPS)
            for path in files:
                self.assertTrue(subprocess.run(["git", "cat-file", "-e", f"HEAD:{path}"], cwd=ROOT).returncode == 0, f"{group} reads {path}")
            for build in builds:
                for package in build.packages:
                    listed = subprocess.run(["git", "ls-tree", "HEAD", f"{build.dir}/{package[2:]}/"], cwd=ROOT, capture_output=True, text=True).stdout
                    self.assertTrue(listed, f"{group} builds {build.dir}/{package}, which does not exist: update PACKAGE_KEYS")

    def test_the_go_modules_are_the_workspace(self):
        use = re.findall(r"^\s*\./(\w+)\s*$", (ROOT / "go.work").read_text(), re.M)
        self.assertEqual(set(use), GO_MODULES)

    def test_a_module_reads_no_other_module_it_does_not_declare(self):
        areas = "|".join(ci_reuse.AREAS)
        for module in ("cli", "server", "relay", "edge", "helper", "shared", "console", "admin"):
            out = subprocess.run(["git", "grep", "-hoE", rf"\.\./+({areas})/[A-Za-z0-9_./-]*", "--", module, ":!*.md", ":!*.lock", ":!*node_modules*"],
                                 cwd=ROOT, capture_output=True, text=True).stdout
            read, paths = ci_reuse.expand([module])
            for ref in {re.sub(r"^(\.\./+)+", "", line) for line in out.split()}:
                with self.subTest(module=module, path=ref):
                    self.assertTrue(ref.split("/")[0] in read or any(ref.startswith(p) for p in paths),
                                    f"{module} reads {ref}: add it to EXTRA in tools/ci_reuse.py")

    def test_every_circleci_job_has_a_group(self):
        import yaml  # installed by the policy job (tools/ci-job.sh); a missing module must fail, not skip
        config = yaml.safe_load((ROOT / ".circleci/continue.yml").read_text())
        names = {job["ci"]["name"] for job in config["workflows"]["test"]["jobs"] if isinstance(job, dict) and "ci" in job}
        self.assertEqual(names - set(ci_reuse.JOB_GROUP), set(), "a job without a group never reuses a result: add it to GROUPS")
        self.assertEqual({j for g, (_, jobs) in ci_reuse.GROUPS.items() for j in jobs if g in ("shared", "cli", "relay", "edge", "helper", "server",
                                                                                              "console", "admin", "smoke", "policy", "e2e", "e2e-multi",
                                                                                              "skip-audit")} - names, set(), "a group names a job the workflow does not run")


    def test_the_github_job_names_are_the_ones_the_groups_name(self):
        import yaml
        jobs = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        self.assertEqual(jobs["platform"]["name"], "${{ matrix.module }} on ${{ matrix.os }}")
        self.assertEqual(jobs["package"]["name"], "package ${{ matrix.target }}")
        self.assertEqual(jobs["s4u"]["name"], ci_reuse.GROUPS["s4u"][1][0])
        self.assertEqual(jobs["macos-root"]["name"], ci_reuse.GROUPS["macos-root"][1][0])
        self.assertEqual(ci_reuse.GROUPS["platform-cli"][1], [f"cli on {os}" for os in ci_reuse.OSES])
        self.assertEqual(ci_reuse.GROUPS["package"][1], [f"package {t}" for t in ci_reuse.PACKAGES])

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


    def test_the_mobile_workflow_plans_runs_and_records_the_group_it_is(self):
        import yaml
        text = (ROOT / ".github/workflows/mobile.yml").read_text()
        jobs = yaml.safe_load(text)["jobs"]
        self.assertEqual([jobs[j]["name"] for j in ("flutter", "apk", "go", "pages", "console")], ci_reuse.GROUPS["mobile"][1])
        for name in ("flutter", "apk", "go", "pages", "console"):  # a failed `changes` runs the job: it only ever skips on a clear reuse
            self.assertEqual(jobs[name]["needs"], "changes")
            self.assertIn("needs.changes.outputs.run != 'false'", jobs[name]["if"])
        self.assertTrue(f'ci_reuse.py hit "{ci_reuse.GROUPS["mobile"][1][1]}"' in text, "the plan step asks about a job of the group")
        self.assertEqual(jobs["record"]["permissions"], {"contents": "write"})
        self.assertEqual(set(jobs["record"]["needs"]), {"changes", "flutter", "apk", "go", "pages", "console"})
        self.assertTrue("ci_reuse.py mark mobile" in text, "the record job marks the group")


KEYS = {group: f"{n:064x}" for n, group in enumerate(ci_reuse.GROUPS)}


class Plan(unittest.TestCase):
    def test_every_group_with_a_donor_is_reused(self):
        plan = ci_reuse.github_plan(KEYS, find=lambda group, key: "a" * 40)
        self.assertEqual(json.loads(plan["platform"]), {"include": []})
        self.assertEqual((plan["run_platform"], plan["run_s4u"], plan["run_macos_root"], plan["run_package"]), ("false",) * 4)
        self.assertEqual(plan["reused"], "platform-shared,platform-cli,s4u,macos-root,package")

    def test_a_cli_only_donor_gap_runs_the_cli_cells_and_nothing_else(self):
        plan = ci_reuse.github_plan(KEYS, find=lambda group, key: None if group in ("platform-cli", "package") else "a" * 40)
        self.assertEqual({(c["os"], c["module"]) for c in json.loads(plan["platform"])["include"]}, {(os, "cli") for os in ci_reuse.OSES})
        self.assertEqual((plan["run_s4u"], plan["run_macos_root"], plan["run_package"]), ("false", "false", "true"))
        self.assertEqual(len(json.loads(plan["package"])["include"]), len(ci_reuse.PACKAGES))

    def test_a_dispatched_run_reuses_nothing_and_a_package_shard_leaves_shared_out(self):
        never = lambda *args: self.fail("a dispatched run looks nothing up")
        plan = ci_reuse.github_plan(KEYS, dispatch=True, shared=False, find=never)  # a whole-suite dispatch has keys to record and still reuses nothing
        self.assertEqual({c["module"] for c in json.loads(plan["platform"])["include"]}, {"cli"})
        self.assertEqual((plan["run_s4u"], plan["run_macos_root"], plan["run_package"], plan["reused"]), ("false", "false", "false", ""))


class Handover(unittest.TestCase):
    """The keys are made once and handed to the jobs: a job only looks its key up."""

    def test_keys_survive_the_handover_and_a_malformed_entry_is_dropped(self):
        self.assertEqual(ci_reuse.decode(ci_reuse.encode(KEYS)), KEYS)
        text = f"cli={KEYS['cli']},nope={KEYS['relay']},relay=short,edge,e2e={KEYS['e2e'].upper()}"
        self.assertEqual(ci_reuse.decode(text), {"cli": KEYS["cli"]})
        self.assertEqual((ci_reuse.decode(""), ci_reuse.decode(None)), ({}, {}))

    def hit(self, job, keys, ls_remote):
        calls = []

        def git(*args):
            calls.append(args)
            return ls_remote(*args)
        real, env = ci_reuse.git, os.environ.get("REUSE_KEYS")
        ci_reuse.git = git
        os.environ["REUSE_KEYS"] = keys
        try:
            return ci_reuse.main(["hit", job]), calls
        finally:
            ci_reuse.git = real
            os.environ.pop("REUSE_KEYS") if env is None else os.environ.__setitem__("REUSE_KEYS", env)

    def test_a_job_looks_its_key_up_without_computing_one(self):
        def fail(*args, **kwargs):
            raise AssertionError("a job must not compute keys (no go list)")
        real = ci_reuse.key, ci_reuse.compiled, ci_reuse.go_bin
        ci_reuse.key = ci_reuse.compiled = ci_reuse.go_bin = fail
        try:
            ref = f"refs/ci-green/relay/{KEYS['relay']}"
            code, calls = self.hit("relay", ci_reuse.encode(KEYS), lambda *args: f"{'a' * 40}\t{ref}\n")
            self.assertEqual((code, calls), (0, [("ls-remote", "origin", ref)]))
            self.assertEqual(self.hit("relay", ci_reuse.encode(KEYS), lambda *args: "")[0], 1)  # no green ref: run
        finally:
            ci_reuse.key, ci_reuse.compiled, ci_reuse.go_bin = real

    def test_a_job_without_a_plan_runs_and_asks_git_nothing(self):
        for keys in ("", "garbage", f"cli={KEYS['cli']}"):  # nothing, unreadable, or no key for this job's group
            code, calls = self.hit("relay", keys, lambda *args: self.fail("no lookup without a key"))
            self.assertEqual((code, calls), (1, []), keys)

    def test_plan_prints_every_group_once_and_the_workflows_hand_it_over(self):
        import yaml
        printed = ci_reuse.encode(ci_reuse.plan_keys("HEAD", ["policy", "smoke"]))
        self.assertEqual(set(ci_reuse.decode(printed)), {"policy", "smoke"})
        config, continued = (yaml.safe_load((ROOT / f".circleci/{n}.yml").read_text()) for n in ("config", "continue"))
        self.assertIn("reuse_keys", continued["parameters"])
        self.assertEqual(continued["parameters"]["reuse_keys"]["default"], "", "no keys: every job runs")
        setup = (ROOT / ".circleci/config.yml").read_text()
        self.assertTrue("ci_reuse.py plan" in setup and '"reuse_keys"' in setup and "|| keys=" in setup, "setup makes the keys once and fails open")
        step = next(s["run"] for s in continued["jobs"]["ci"]["steps"] if isinstance(s, dict) and s.get("run", {}).get("name", "").startswith("reuse"))
        self.assertEqual(step["environment"]["REUSE_KEYS"], "<< pipeline.parameters.reuse_keys >>")
        github = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        self.assertEqual(github["changes"]["outputs"]["keys"], "${{ steps.reuse.outputs.keys }}")
        record = next(s for s in github["ci"]["steps"] if "ci_reuse.py record" in s.get("run", ""))
        self.assertEqual(record["env"]["REUSE_KEYS"], "${{ needs.changes.outputs.keys }}")
        mobile = yaml.safe_load((ROOT / ".github/workflows/mobile.yml").read_text())["jobs"]
        self.assertEqual(mobile["changes"]["outputs"]["keys"], "${{ steps.reuse.outputs.keys }}")
        self.assertEqual(mobile["record"]["steps"][-1]["env"]["REUSE_KEYS"], "${{ needs.changes.outputs.keys }}")


class Loud(unittest.TestCase):
    """A recording that cannot happen is on the run page (2026-12-18: a whole-suite dispatch recorded nothing and said nothing)."""

    def run_main(self, argv, keys):
        import contextlib, io
        real = os.environ.get("REUSE_KEYS")
        os.environ["REUSE_KEYS"] = keys
        out, err = io.StringIO(), io.StringIO()
        try:
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = ci_reuse.main(argv)
        finally:
            os.environ.pop("REUSE_KEYS") if real is None else os.environ.__setitem__("REUSE_KEYS", real)
        return code, out.getvalue(), err.getvalue()

    def test_a_record_without_keys_fails_and_warns(self):
        code, out, err = self.run_main(["record", "--repo", "o/r", "--sha", "HEAD", "--run-id", "1"], "")
        self.assertEqual(code, 1)
        self.assertIn("::warning::ci reuse: record: no reuse keys", out)

    def test_a_mark_without_its_key_fails_and_warns(self):
        code, out, _ = self.run_main(["mark", "mobile", "--sha", "HEAD"], f"cli={KEYS['cli']}")
        self.assertEqual((code, "::warning::ci reuse: mark: no key for mobile" in out), (1, True))

    def test_the_log_says_which_job_kept_a_group_from_being_recorded(self):
        circle = {"statuses": [{"context": f"ci/circleci: {j}", "state": "success"} for j in ci_reuse.GROUPS["cli"][1] if j != "cli-shard-3"]}
        fetch = lambda path: json.dumps(circle if path.endswith("/status?per_page=100") else {"check_runs": []} if "check-runs" in path else {"jobs": []})
        import contextlib, io
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            recorded, failed = ci_reuse.record("o/r", "HEAD", "1", KEYS, fetch, lambda *args: "")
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
            self.assertEqual(ci_reuse.record("o/r", "HEAD", "1", KEYS, fetch, run), ([], ["relay"]))
        self.assertIn("::warning::ci reuse: could not record relay", out.getvalue())

    def test_a_whole_suite_dispatch_is_a_verdict_and_a_narrowed_one_is_not(self):
        import yaml
        jobs = yaml.safe_load((ROOT / ".github/workflows/test.yml").read_text())["jobs"]
        verdict = jobs["ci"]["if"]
        for needed in ("github.event_name == 'push'", "inputs.packages == ''", "inputs.run == ''", "inputs.count == '1'", "!inputs.norace", "inputs.shared"):
            self.assertIn(needed, verdict)
        reuse = next(step for step in jobs["changes"]["steps"] if step.get("id") == "reuse")
        for narrowed in ("inputs.packages != ''", "inputs.run != ''", "inputs.count != '1'", "inputs.norace", "!inputs.shared"):
            self.assertIn(narrowed, reuse["env"]["NO_KEYS"])  # the same cases, so no keys are made for a run nobody records
        mobile = yaml.safe_load((ROOT / ".github/workflows/mobile.yml").read_text())["jobs"]["record"]["if"]
        self.assertIn("github.event_name == 'workflow_dispatch'", mobile)


class Record(unittest.TestCase):
    def test_a_group_is_recorded_only_when_every_one_of_its_jobs_is_green(self):
        circle = {"statuses": [{"context": f"ci/circleci: {j}", "state": "success"} for j in ci_reuse.GROUPS["cli"][1] if j != "cli-shard-3"] +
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
        self.assertEqual(ci_reuse.record("o/r", "HEAD", "1", KEYS, fetch, run), (["relay", "s4u"], []))
        self.assertEqual(ci_reuse.record("o/r", "HEAD", "1", {}, fetch, run), ([], []), "no keys, nothing recorded")
        self.assertEqual(pushed, ["relay", "s4u"])
        self.assertEqual(run_refs, [f"HEAD:refs/ci-green/relay/{KEYS['relay']}", f"HEAD:refs/ci-green/s4u/{KEYS['s4u']}"])


if __name__ == "__main__":
    unittest.main()
