#!/usr/bin/env python3
"""Tests for ci_changes on a real repository: only marketing/ or WHITEBOARD.md on tested code skips; everything else runs the full suite."""
import functools, subprocess, sys, tempfile, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_changes  # noqa: E402


class Anchor(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.addCleanup(self.dir.cleanup)
        self.git("init", "-q")
        self.base = self.commit("cli/main.go", "marketing/index.astro")

    def git(self, *args):
        return subprocess.run(["git", "-C", self.dir.name, "-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false", *args],
                              capture_output=True, text=True, check=True).stdout

    def commit(self, *paths, text=None):
        for path in paths:
            file = Path(self.dir.name, path)
            file.parent.mkdir(parents=True, exist_ok=True)
            file.write_text(text or (file.read_text() if file.exists() else "") + "x\n")
        self.git("add", "-A")
        self.git("commit", "-q", "--allow-empty", "-m", "c")
        return self.git("rev-parse", "HEAD").strip()

    def anchor(self, head, *tested):
        return ci_changes.anchor(head, lambda sha: sha in tested, functools.partial(self.git))

    def test_marketing_and_whiteboard_on_tested_code_skip(self):
        self.assertEqual(self.anchor(self.commit("marketing/index.astro", "WHITEBOARD.md"), self.base), self.base)

    def test_the_oldest_tested_commit_is_the_run_that_tested_the_code(self):
        one = self.commit("marketing/a.md")
        self.assertEqual(self.anchor(self.commit("marketing/b.md"), self.base, one), self.base)

    def test_anything_else_runs_everything(self):
        for path in ("cli/main.go", "docs/a.md", "CHECKLIST.md", "package.json", "brand/x.css"):
            with self.subTest(path):
                tested = self.git("rev-parse", "HEAD").strip()
                self.assertIsNone(self.anchor(self.commit("marketing/a.md", path), tested))

    def test_code_pushed_together_with_marketing_has_no_run_of_its_own_so_runs_everything(self):
        self.commit("cli/main.go")
        self.assertIsNone(self.anchor(self.commit("marketing/a.md"), self.base))

    def test_a_file_moved_into_marketing_is_a_code_change(self):
        self.git("mv", "cli/main.go", "marketing/main.go")
        self.assertIsNone(self.anchor(self.commit(), self.base))

    def test_an_empty_commit_or_no_tested_ancestor_runs_everything(self):
        self.assertIsNone(self.anchor(self.commit(), self.base))
        self.assertIsNone(self.anchor(self.commit("marketing/a.md")))


if __name__ == "__main__":
    unittest.main()
