"""The pre-commit hook refuses a commit whose staged Go files gofmt would rewrite."""
import subprocess
import tempfile
import unittest
from pathlib import Path

HOOK = Path(__file__).resolve().parent / "pre-commit"
FORMATTED = "package a\n\nfunc A() int { return 1 }\n"
UNFORMATTED = "package a\nfunc A() int {return 1}\n"


def git(repo, *args):
    return subprocess.run(["git", "-C", str(repo), *args], check=True, capture_output=True, text=True).stdout.strip()


class PreCommitTest(unittest.TestCase):
    def setUp(self):
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        self.repo = Path(self.directory.name)
        git(self.repo, "init", "-q", "-b", "main")
        git(self.repo, "config", "user.email", "t@example.test")
        git(self.repo, "config", "user.name", "t")
        self.write("README.md", "x\n")
        self.commit("base")

    def write(self, path, text):
        file = self.repo / path
        file.parent.mkdir(parents=True, exist_ok=True)
        file.write_text(text)

    def commit(self, message):
        git(self.repo, "add", "-A")
        git(self.repo, "commit", "-q", "-m", message)

    def run_hook(self):
        return subprocess.run([str(HOOK)], cwd=self.repo, capture_output=True, text=True)

    def test_no_staged_go_files_does_nothing(self):
        self.write("notes.txt", "a note\n")
        self.write("unstaged/u.go", UNFORMATTED)  # unformatted but not staged: not this commit's business
        self.write("staged/s.go", FORMATTED)
        git(self.repo, "add", "notes.txt", "staged/s.go")
        result = self.run_hook()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertEqual(result.stderr, "")
        self.assertEqual((self.repo / "unstaged/u.go").read_text(), UNFORMATTED)

    def test_only_go_files_are_checked(self):
        self.write("notes.txt", "a note\n")
        git(self.repo, "add", "notes.txt")
        self.assertEqual(self.run_hook().returncode, 0)

    def test_a_formatted_staged_go_file_passes(self):
        self.write("cli/a/a.go", FORMATTED)
        git(self.repo, "add", "cli/a/a.go")
        result = self.run_hook()
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_an_unformatted_staged_go_file_is_rewritten_named_and_refused(self):
        self.write("cli/a/a.go", UNFORMATTED)
        git(self.repo, "add", "cli/a/a.go")
        result = self.run_hook()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("cli/a/a.go", result.stderr)
        self.assertEqual((self.repo / "cli/a/a.go").read_text(), FORMATTED)  # rewritten in the working tree
        self.assertEqual(git(self.repo, "show", ":cli/a/a.go"), UNFORMATTED.strip())  # the staged blob is untouched

    def test_re_adding_the_rewritten_file_lets_the_commit_through(self):
        self.write("cli/a/a.go", UNFORMATTED)
        git(self.repo, "add", "cli/a/a.go")
        self.assertEqual(self.run_hook().returncode, 1)
        git(self.repo, "add", "cli/a/a.go")
        self.assertEqual(self.run_hook().returncode, 0)

    def test_a_staged_deletion_is_not_checked(self):
        self.write("cli/a/a.go", FORMATTED)
        self.commit("add a")
        git(self.repo, "rm", "-q", "cli/a/a.go")
        self.assertEqual(self.run_hook().returncode, 0)

    def test_a_staged_go_file_gofmt_cannot_parse_refuses_the_commit(self):
        self.write("cli/a/a.go", "package a\n\nfunc A( {\n")
        git(self.repo, "add", "cli/a/a.go")
        result = self.run_hook()
        self.assertEqual(result.returncode, 1, result.stderr)
        self.assertIn("could not read", result.stderr)
