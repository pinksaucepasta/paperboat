"""The pre-push hook refuses a pushed commit with badly formatted files or a source-policy violation."""
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

HOOK = Path(__file__).resolve().parent / "pre-push"


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True).stdout.strip()


class PrePushTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.repo = Path(directory.name)
        git(self.repo, "init", "-q", "-b", "main")
        git(self.repo, "config", "user.email", "t@example.test")
        git(self.repo, "config", "user.name", "t")
        self.write("cli/go.mod", "module example.test/cli\n\ngo 1.21\n")
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
        self.write("tools/checks/verify-source-policy.sh",
                   "#!/bin/sh\n# stand-in: fails when the module holds violation.go\n"
                   '[ ! -e violation.go ] || { echo "policy: unreviewed occurrence at violation.go:1"; exit 1; }\n')
        (self.repo / "tools/checks/verify-source-policy.sh").chmod(0o755)
        self.base = self.commit("base")

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def commit(self, message):
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "-m", message)
        return git(self.repo, "rev-parse", "HEAD")

    def push(self, local, remote="0" * 40, **extra):
        return subprocess.run([str(HOOK)], cwd=self.repo, input=f"refs/heads/main {local} refs/heads/main {remote}\n",
                              capture_output=True, text=True, env={**os.environ, **extra})

    def test_an_unformatted_go_file_is_refused(self):
        self.write("cli/a/b.go", "package a\nfunc B() int {return A()}\n")
        result = self.push(self.commit("unformatted"), self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("cli/a/b.go is not gofmt-formatted", result.stderr)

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
        refused = self.push(self.commit("unformatted"))
        self.assertEqual(refused.returncode, 1, refused.stderr)
        self.assertIn("console: not formatted: a.ts; run `cd console && bun run format` and commit", refused.stderr)
        self.write("console/a.ts", "export const a = 1\n")
        passed = self.push(self.commit("formatted"))
        self.assertEqual(passed.returncode, 0, passed.stderr)

    def test_a_source_policy_violation_is_refused(self):
        self.write("cli/violation.go", "package a\n\nfunc Violation() int { return 1 }\n")
        result = self.push(self.commit("violation"), self.base)
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("cli: source-policy failed", result.stderr)
        self.assertIn("policy: unreviewed occurrence at violation.go:1", result.stderr)

    def test_the_pushed_commit_is_checked_and_the_checkout_stays_as_it_is(self):
        self.write("cli/violation.go", "package a\n")
        broken = self.commit("violation")
        (self.repo / "cli/violation.go").unlink()
        self.write("cli/a/a.go", "package a\n\nfunc A() int { return 2 }\n")
        fixed = self.commit("fixed")
        self.assertEqual(self.push(broken, self.base).returncode, 1)
        result = self.push(fixed, broken, GIT_DIR=str(self.repo / ".git"))  # git sets GIT_DIR for a hook
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(git(self.repo, "rev-parse", "HEAD"), fixed)
        self.assertEqual(git(self.repo, "status", "--porcelain"), "")

    def test_deleting_a_ref_is_not_checked(self):
        self.assertEqual(self.push("0" * 40, self.base).returncode, 0)


if __name__ == "__main__":
    unittest.main()
