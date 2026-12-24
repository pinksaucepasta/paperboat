"""The pre-push hook refuses a pushed commit that does not build on a clean checkout.

With PB_PREPUSH_HOST the build runs through the real tools/remote-test.sh; `ssh` and `rsync` are stand-ins that make a local
directory the remote host, so these tests compile here: run them where `go build` is allowed (not on oracle).
"""
import atexit
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

HOOK = Path(__file__).resolve().parent / "pre-push"

# The stand-in remote host, shared by the tests so its Go build cache stays warm.
REMOTE = Path(tempfile.mkdtemp(prefix="pb-hook-remote-"))
atexit.register(shutil.rmtree, REMOTE, ignore_errors=True)
SSH = """#!/usr/bin/env bash
while [ "$1" = -o ]; do shift 2; done
host=$1; shift
echo "$host" >> "$FAKE_REMOTE/hosts"
echo "$host $*" >> "$FAKE_REMOTE/commands"
[ "$host" != unreachable ] || { echo "ssh: connect to host unreachable: timed out" >&2; exit 255; }
cd "$FAKE_REMOTE/home" && HOME=$FAKE_REMOTE/home exec bash -c "$*"
"""
RSYNC = """#!/usr/bin/env bash
set -e
src=${@: -2:1} dst=${@: -1}
[ "${dst%%:*}" != unreachable ] || exit 255
dst=$FAKE_REMOTE/home/${dst#*:}
rm -rf "$dst" && mkdir -p "$dst" && cp -a "$src". "$dst"
"""
(REMOTE / "home").mkdir()
(REMOTE / "bin").mkdir()
for stand_in, text in (("ssh", SSH), ("rsync", RSYNC)):
    (REMOTE / "bin" / stand_in).write_text(text)
    (REMOTE / "bin" / stand_in).chmod(0o755)


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True).stdout.strip()


class PrePushTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        # A fixed name: remote-test.sh names its sync tree after the checkout.
        self.repo = Path(self.directory.name) / "repo"
        self.repo.mkdir()
        (REMOTE / "hosts").write_text("")
        (REMOTE / "commands").write_text("")
        git(self.repo, "init", "-q", "-b", "main")
        git(self.repo, "config", "user.email", "t@example.test")
        git(self.repo, "config", "user.name", "t")
        self.write("cli/go.mod", "module example.test/cli\n\ngo 1.21\n")
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
        self.write("README.md", "x\n")
        self.write_policy_stub()
        self.write_lint_stub()
        self.write("tools/error-words.py", "")  # a word list that is never stale
        self.base = self.commit("base")

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def commit(self, message):
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "-m", message)
        return git(self.repo, "rev-parse", "HEAD")

    def environment(self, **extra):
        env = {"PATH": f"{REMOTE / 'bin'}:{subprocess.os.environ['PATH']}", "HOME": subprocess.os.environ["HOME"],
               "GOFLAGS": "-mod=mod", "FAKE_REMOTE": str(REMOTE), "PB_PREPUSH_HOST": "fakehost"}
        env.update(extra)
        return {name: value for name, value in env.items() if value is not None}

    def push(self, local, remote="0" * 40, ref="refs/heads/main", **extra):
        return subprocess.run([str(HOOK)], cwd=self.repo, input=f"{ref} {local} {ref} {remote}\n",
                              capture_output=True, text=True, env=self.environment(**extra))

    def contacted(self):
        return list(dict.fromkeys((REMOTE / "hosts").read_text().split()))

    def test_an_unformatted_go_file_is_refused_even_when_the_build_is_skipped(self):
        self.write("cli/a/b.go", "package a\nfunc B() int {return A()}\n")
        head = self.commit("unformatted")
        for skip in ("1", None):
            result = self.push(head, self.base, PB_PREPUSH_SKIP=skip)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn("cli/a/b.go is not gofmt-formatted", result.stderr)
        self.assertEqual(self.contacted(), [])  # refused here, no remote host used

    def write_policy_stub(self):
        self.write("tools/verify-source-policy.sh",
                   "#!/bin/sh\n# test stand-in: fails when the module holds violation.go\n"
                   '[ ! -e violation.go ] || { echo "policy: unreviewed occurrence at violation.go:1"; exit 1; }\n')
        (self.repo / "tools/verify-source-policy.sh").chmod(0o755)

    def write_lint_stub(self):
        self.write("tools/verify-static-analysis.sh",
                   "#!/bin/sh\n# test stand-in: fails when a given directory holds lint.go\n"
                   'cd "$1"; shift\n'
                   'for d in "$@"; do [ ! -e "$d/lint.go" ] || { echo "$d/lint.go:3:6: func unused is unused (U1000)"; exit 1; }; done\n')
        (self.repo / "tools/verify-static-analysis.sh").chmod(0o755)

    def test_a_lint_finding_in_a_changed_package_is_refused_and_named_in_the_last_line(self):
        self.write("cli/old/lint.go", "package old\n\nfunc unused() {}\n")
        before = self.commit("an old finding in a package this push does not touch")
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        result = self.push(self.commit("clean"), before)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.write("cli/a/lint.go", "package a\n\nfunc unused() {}\n")
        result = self.push(self.commit("unused"), before)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("cli: static analysis failed", result.stderr)
        self.assertIn("func unused is unused (U1000)", result.stderr)
        self.assertIn("a/lint.go:3:6: func unused is unused", result.stderr.splitlines()[-1])

    def test_a_stale_generated_file_is_refused_only_when_the_push_touches_its_inputs(self):
        self.write("tools/error-words.py", "import sys; print('the word list is out of date'); sys.exit(1)\n")
        self.write("server/Makefile", "generate-check:\n\t@echo generated sqlc output is stale; exit 1\n")
        before = self.commit("both generated files are stale")
        hook = self.ci_hook(self.CI_STAND_IN)
        self.write("cli/a/a_test.go", "package a\n")
        head = self.commit("a test file is no input")
        result = self.push_ci(hook, head, before)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.write("server/internal/db/migrations/1_x.sql", "select 1;\n")
        migration = self.commit("a migration, no Go file")
        result = self.push_ci(hook, migration, head)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("run `make -C server generate`", result.stderr)
        self.assertIn("generated sqlc output is stale", result.stderr.splitlines()[-1])
        self.assertNotIn("the word list", result.stderr)
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        result = self.push_ci(hook, self.commit("a Go file"), migration)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("the word list is out of date", result.stderr.splitlines()[-1])

    def test_an_unformatted_web_file_is_refused_with_the_command_that_fixes_it(self):
        # A stand-in Prettier: "formatted" is a file without a double space.
        self.write("console/node_modules/prettier/package.json", '{"name": "prettier", "main": "index.mjs"}\n')
        self.write("console/node_modules/prettier/index.mjs",
                   "export default {\n"
                   "  getFileInfo: async () => ({ ignored: false, inferredParser: 'babel' }),\n"
                   "  resolveConfig: async () => null,\n"
                   "  check: async (source) => !source.includes('  '),\n"
                   "}\n")
        self.write("console/package.json", '{"name": "console"}\n')
        self.write(".gitignore", "node_modules\n")
        self.write("console/a.ts", "export const a =  1\n")
        refused = self.push(self.commit("unformatted"), PB_PREPUSH_SKIP="1")
        self.assertEqual(refused.returncode, 1, refused.stderr)
        self.assertIn("console: not formatted: a.ts; run `cd console && bun run format` and commit", refused.stderr)
        self.write("console/a.ts", "export const a = 1\n")
        passed = self.push(self.commit("formatted"), PB_PREPUSH_SKIP="1")
        self.assertEqual(passed.returncode, 0, passed.stderr)

    def test_a_source_policy_violation_is_refused_even_when_the_build_is_skipped(self):
        self.write_policy_stub()
        self.write("cli/violation.go", "package a\n\nfunc Violation() int { return 1 }\n")
        head = self.commit("violation")
        for skip in ("1", None):
            result = self.push(head, self.base, PB_PREPUSH_SKIP=skip)
            self.assertEqual(result.returncode, 1, result.stderr)
            self.assertIn("cli: source-policy failed", result.stderr)
            self.assertIn("policy: unreviewed occurrence at violation.go:1", result.stderr)
        self.assertEqual(self.contacted(), [])  # refused here, no remote host used

    def test_source_policy_passes_silently_on_a_clean_module(self):
        self.write_policy_stub()
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
        head = self.commit("clean")
        result = self.push(head, self.base, PB_PREPUSH_SKIP="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("source-policy failed", result.stderr)
        self.assertEqual(self.contacted(), [])

    def test_skip_does_not_build(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Helper() }\n")  # Helper is undefined
        head = self.commit("does not build")
        result = self.push(head, self.base, PB_PREPUSH_SKIP="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("WARNING: PB_PREPUSH_SKIP=1", result.stderr)
        self.assertIn("SKIPPED", result.stderr)
        self.assertNotIn("go build failed", result.stderr)
        self.assertEqual(self.contacted(), [])

    def test_a_ci_branch_skips_the_build_and_vet_step_only(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Helper() }\n")  # Helper is undefined
        head = self.commit("does not build")
        result = self.push(head, ref="refs/heads/ci/x-1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("throwaway CI branch", result.stderr)
        self.assertEqual(self.contacted(), [])  # no build and vet check was started
        result = self.push(head, ref="refs/heads/feature")  # every other branch is built
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("go build failed", result.stderr)
        self.write("cli/a/c.go", "package a\nfunc C() int {return 1}\n")
        unformatted = self.commit("unformatted")
        result = self.push(unformatted, head, ref="refs/heads/ci/x-1")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("cli/a/c.go is not gofmt-formatted", result.stderr)

    def test_the_rollback_check_runs_even_when_the_remote_step_is_skipped(self):
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
        recent = self.commit("change A")
        git(self.repo, "update-ref", "refs/remotes/origin/main", recent)
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
        head = self.commit("stale tree")
        result = self.push(head, recent, PB_PREPUSH_SKIP="1")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn(f"Reverts: {recent}", result.stderr)

    def test_a_commit_already_on_an_origin_branch_is_not_judged_again(self):
        # A lane branch already on origin went through a stale tree and back (merges of the 12-16 mobile lane did); its
        # tip keeps main's change. Pushing it to main checks only what is new, not the lane's already-pushed history.
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
        recent = self.commit("change A")
        git(self.repo, "update-ref", "refs/remotes/origin/main", recent)
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
        self.commit("stale tree")
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
        lane = self.commit("main's change back")
        git(self.repo, "update-ref", "refs/remotes/origin/lane", lane)
        self.write("README.md", "new\n")
        head = self.commit("new work on top")
        result = self.push(head, recent, PB_PREPUSH_SKIP="1")
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("Reverts:", result.stderr)

    def test_a_merge_that_keeps_a_judged_deletion_is_not_judged_again(self):
        base = git(self.repo, "rev-parse", "HEAD").strip()
        self.write("new.txt", "new\n")
        added = self.commit("add a file")
        git(self.repo, "update-ref", "refs/remotes/origin/main", added)
        git(self.repo, "rm", "-q", "new.txt")
        git(self.repo, "commit", "-qm", f"the file goes\n\nReverts: {added}")
        gone = git(self.repo, "rev-parse", "HEAD").strip()
        tree = git(self.repo, "rev-parse", "HEAD^{tree}").strip()

        def merge(first):  # its other parent is a lane that still has the file
            return git(self.repo, "commit-tree", tree, "-p", first, "-p", added, "-m", "merge").strip()

        kept = self.push(merge(gone), added, PB_PREPUSH_SKIP="1")
        self.assertEqual(kept.returncode, 0, kept.stderr)
        stale = self.push(merge(base), added, PB_PREPUSH_SKIP="1")  # a parent that never had the file drops it silently
        self.assertEqual(stale.returncode, 1, stale.stderr)
        self.assertIn(f"Reverts: {added}", stale.stderr)

    def test_the_pushed_commit_is_checked_not_head(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Missing() }\n")
        broken = self.commit("broken")
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        self.commit("fixed, not pushed")
        result = self.push(broken, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("undefined: Missing", result.stderr)

    def go_commit(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        return self.commit("add b")

    def test_an_unreachable_host_refuses_the_push(self):
        result = self.push(self.go_commit(), self.base, PB_PREPUSH_HOST="unreachable")
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("did not start", result.stderr)

    def test_a_check_that_ends_without_its_verdict_refuses_the_push(self):
        # The connection drops after the check started: exit 0 and silence must not pass.
        cut = Path(self.directory.name) / "cut"
        cut.mkdir()
        (cut / "ssh").write_text('#!/bin/sh\ncase "$*" in *"bash -s"*) cat >/dev/null; echo "pre-push-remote: checking" ;; *uname*) echo Linux ;; esac\n')
        (cut / "ssh").chmod(0o755)
        path = f"{cut}:{self.environment()['PATH']}"
        result = self.push(self.go_commit(), self.base, PATH=path)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("the check on fakehost failed", result.stderr)

    def ci_hook(self, fake):
        """A copy of the hook beside a stand-in tools/circle-test.sh (fake is its body); returns the copy's path."""
        tools = Path(self.directory.name) / "ci-tools"
        (tools / "hooks").mkdir(parents=True)
        shutil.copy2(HOOK, tools / "hooks" / "pre-push")
        (tools / "circle-test.sh").write_text("#!/usr/bin/env bash\n" + fake)
        (tools / "circle-test.sh").chmod(0o755)
        return tools / "hooks" / "pre-push"

    def push_ci(self, hook, local, remote):
        env = self.environment(PB_PREPUSH_HOST=None)
        return subprocess.run([str(hook)], cwd=self.repo, input=f"refs/heads/main {local} refs/heads/main {remote}\n",
                              capture_output=True, text=True, env=env)

    # What circle-test.sh does for the prepush job: unpack the commit it was given with the plan file added as
    # .pb-prepush-plan.json, run the hook's own --check-tree on it, and keep the job's output as
    # $TMPDIR/circle-test-<sha>-<pid>/prepush.log. The plan never rides on the command line.
    CI_STAND_IN = """
[ "$*" = prepush ] || { echo "unexpected arguments: $*" >&2; exit 2; }
echo "$CIRCLE_TEST_COMMIT" > "$FAKE_REMOTE/ci-commit"
tree=$(mktemp -d); git archive "$CIRCLE_TEST_COMMIT" | tar x -C "$tree"; cp "$CIRCLE_TEST_PLAN" "$tree/.pb-prepush-plan.json"
log=$TMPDIR/circle-test-x-$$; mkdir -p "$log"
(cd "$tree" && python3 "$(dirname "$0")/hooks/pre-push" --check-tree @.pb-prepush-plan.json) > "$log/prepush.log" 2>&1; code=$?
echo "circle-test: prepush: $( [ $code = 0 ] && echo success || echo failed ) https://circleci.example.test/jobs/1" >&2
exit $code
"""

    def test_by_default_the_check_runs_on_a_circleci_job_for_the_pushed_commit_not_on_a_host(self):
        head = self.go_commit()
        self.write("cli/a/c.go", "package a\n\nfunc C() int { return Missing() }\n")
        self.commit("not pushed")
        result = self.push_ci(self.ci_hook(self.CI_STAND_IN), head, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("on a new CircleCI job", result.stderr)
        self.assertEqual((REMOTE / "ci-commit").read_text().strip(), head)
        self.assertEqual(self.contacted(), [])  # no ssh to any host

    def test_a_plan_far_over_a_pipeline_parameter_limit_reaches_the_job_as_a_file(self):
        # CircleCI answered HTTP 400 to a long -run value: a branch with a big diff could not be pushed.
        for n in range(2500):
            self.write(f"cli/{'long_package_directory_name_' * 2}{n}/p.go", "package p\n")
        head = self.commit("many packages")
        hook = self.ci_hook("""
[ "$*" = prepush ] || { echo "unexpected arguments: $*" >&2; exit 2; }
size=$(wc -c < "$CIRCLE_TEST_PLAN"); [ "$size" -gt 100000 ] || { echo "plan is only $size bytes" >&2; exit 2; }
log=$TMPDIR/circle-test-x-$$; mkdir -p "$log"
printf 'pre-push-remote: checking\\npre-push-remote: ok cli\\npre-push-remote: passed\\n' > "$log/prepush.log"
""")
        result = self.push_ci(hook, head, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_failed_ci_check_refuses_the_push_and_names_the_job_link(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Missing() }\n")
        head = self.commit("broken")
        result = self.push_ci(self.ci_hook(self.CI_STAND_IN), head, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("undefined: Missing", result.stderr)
        self.assertIn("https://circleci.example.test/jobs/1", result.stderr)

    def test_a_ci_job_that_never_reports_refuses_the_push(self):
        # CircleCI ended the job (or the API failed) without the check's verdict: green or silence must not pass.
        hook = self.ci_hook('echo "circle-test: prepush: success https://circleci.example.test/jobs/2" >&2\n')
        result = self.push_ci(hook, self.go_commit(), self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("did not start", result.stderr)
        self.assertIn("https://circleci.example.test/jobs/2", result.stderr)

    def test_no_ci_runner_script_refuses_the_push(self):
        hook = self.ci_hook("exit 2\n")
        (hook.parent.parent / "circle-test.sh").unlink()
        result = self.push_ci(hook, self.go_commit(), self.base)
        self.assertEqual(result.returncode, 1, result.stderr)

    def test_recent_main_file_versions_need_an_explicit_revert(self):
        self.write("console/usage.txt", "old usage card\n")
        self.commit("older version of the card")
        self.write("console/usage.txt", "usage card\n")
        recent = self.commit("publish usage card")
        git(self.repo, "update-ref", "refs/remotes/origin/main", recent)

        self.write("server-fix.txt", "unrelated fix\n")
        self.write("console/usage.txt", "updated usage card\n")
        normal = self.commit("edit the recently added usage card")
        result = self.push(normal, recent)
        self.assertEqual(result.returncode, 0, result.stderr)

        self.write("console/usage.txt", "old usage card\n")
        stale = self.commit("unrelated fix with a stale console tree")
        self.write("console/usage.txt", "updated usage card\n")
        restored = self.commit("restore the card in a later commit")
        result = self.push(restored, recent)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("console/usage.txt", result.stderr)
        self.assertIn(f"Reverts: {recent}", result.stderr)
        self.assertIn(stale[:10], result.stderr)

        git(self.repo, "reset", "--hard", stale)
        git(self.repo, "commit", "--amend", "--no-edit", "--trailer", f"Reverts: {recent}")
        intentional = git(self.repo, "rev-parse", "HEAD")
        result = self.push(intentional, recent)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_the_pushing_checkout_stays_on_its_branch(self):
        # Git sets GIT_DIR for hooks; with it, the build tree's forced checkout used to detach the
        # pushing checkout's HEAD at the pushed commit.
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        head = self.commit("add b")
        self.write("cli/a/c.go", "package a\n\nfunc C() int { return A() }\n")
        second = self.commit("add c")
        self.write("cli/a/d.go", "package a\n\nfunc D() int { return A() }\n")
        self.commit("add d, not pushed")
        env = self.environment(GIT_DIR=str(self.repo / ".git"))
        for pushed, remote in ((head, self.base), (second, head)):  # the second push reuses the build tree
            result = subprocess.run([str(HOOK)], cwd=self.repo, input=f"refs/heads/main {pushed} refs/heads/main {remote}\n",
                                    capture_output=True, text=True, env=env)
            self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(git(self.repo, "symbolic-ref", "--short", "HEAD"), "main")
        self.assertEqual(git(self.repo, "status", "--porcelain"), "")

    def docs_package(self):
        # Stands in for cli/cmd/pb: its TestCLIReference fails while docs/stale exists.
        self.write("cli/cmd/pb/pb.go", "package main\n\nfunc main() {}\n")
        self.write("cli/cmd/pb/docs_test.go", 'package main\n\nimport ("os"; "testing")\n\nfunc TestCLIReference(t *testing.T) {\n\tif _, err := os.Stat("../../../docs/stale"); err == nil {\n\t\tt.Fatal("missing or stale; run make cli-docs")\n\t}\n}\n')
        self.write("docs/stale", "x\n")
        return self.commit("docs package")

    def test_help_text_changed_without_regenerated_docs_is_refused_before_push(self):
        base = self.docs_package()
        self.write("cli/cmd/pb/pb.go", "package main\n\nfunc main() { _ = \"new help\" }\n")
        head = self.commit("change help")
        result = self.push(head, base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("TestCLIReference failed; run `make cli-docs`", result.stderr)

    def test_the_docs_test_does_not_run_for_other_packages(self):
        base = self.docs_package()
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        head = self.commit("add b")
        result = self.push(head, base)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_commit_that_builds_passes(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        head = self.commit("add b")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_file_left_out_of_the_commit_is_refused_even_though_the_working_tree_builds(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Helper() }\n")  # uses a helper that lives in an untracked file
        self.write("cli/a/helper.go", "package a\n\nfunc Helper() int { return 2 }\n")
        git(self.repo, "add", "cli/a/b.go")
        git(self.repo, "commit", "-q", "-m", "forgot helper.go")
        head = git(self.repo, "rev-parse", "HEAD")
        self.assertEqual(subprocess.run(["go", "build", "./..."], cwd=self.repo / "cli", capture_output=True).returncode, 0, "the working tree builds")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("go build failed", result.stderr)
        self.assertIn("undefined: Helper", result.stderr)

    def test_a_vet_failure_in_a_changed_package_is_refused(self):
        self.write("cli/a/b.go", 'package a\n\nimport "fmt"\n\nfunc B() { fmt.Printf("%d", "x") }\n')
        head = self.commit("bad format")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("go vet failed", result.stderr)

    def test_a_push_that_touches_no_module_is_instant_and_deleting_a_ref_is_ignored(self):
        self.write("README.md", "docs only\n")
        head = self.commit("docs")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertNotIn("building", result.stderr)
        self.assertEqual(self.push("0" * 40, head).returncode, 0)

    def test_a_rebase_over_non_go_commits_is_not_rebuilt_but_a_go_change_is(self):
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return A() }\n")
        first = self.commit("add b")
        self.assertEqual(self.push(first, self.base).returncode, 0)
        self.write("README.md", "someone else's docs commit\n")
        rebased = self.commit("docs")
        result = self.push(rebased, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("not rebuilt", result.stderr)
        self.write("cli/a/c.go", "package a\n\nfunc C() int { return Missing() }\n")
        broken = self.commit("go change")
        result = self.push(broken, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("undefined: Missing", result.stderr)

    def test_a_package_whose_go_files_were_all_deleted_is_not_a_build_error(self):
        # Deleting cli/internal/controlsync/*.go while keeping its proto/ subpackage left a changed
        # directory with no Go files; `go build ./thatdir` failed and the hook refused a green push.
        self.write("cli/a/gone/g.go", "package gone\n\nfunc G() int { return 1 }\n")
        self.write("cli/a/gone/sub/s.go", "package sub\n\nfunc S() int { return 2 }\n")
        before = self.commit("add gone and gone/sub")
        git(self.repo, "rm", "-q", "cli/a/gone/g.go")
        head = self.commit("delete gone, keep gone/sub")
        result = self.push(head, before)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_directory_with_only_test_files_does_not_fail_the_build(self):
        self.write("cli/a/onlytest/x_test.go", 'package onlytest\n\nimport "testing"\n\nfunc TestX(t *testing.T) {}\n')
        head = self.commit("a package with only a test file")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_a_vet_failure_in_a_test_only_directory_is_still_refused(self):
        self.write("cli/a/onlytest/x_test.go", 'package onlytest\n\nimport (\n\t"fmt"\n\t"testing"\n)\n\nfunc TestX(t *testing.T) { fmt.Printf("%d", "x") }\n')
        head = self.commit("bad test")
        result = self.push(head, self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("go vet failed", result.stderr)

    def test_without_a_base_to_diff_against_the_whole_module_is_built(self):
        # A new branch in a clone without origin/main: nothing to diff, so every package is built.
        self.write("cli/a/b.go", "package a\n\nfunc B() int { return Missing() }\n")
        head = self.commit("broken")
        result = self.push(head)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("undefined: Missing", result.stderr)

    def test_without_a_base_a_building_module_passes(self):
        self.assertEqual(self.push(self.base).returncode, 0)


if __name__ == "__main__":
    unittest.main()
