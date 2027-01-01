"""options.py: what a hand-started CircleCI run may set, and that the values arrive unchanged.
Run: python3 tools/ci/test_options.py"""
import os
import shlex
import subprocess
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import options  # noqa: E402

SCRIPT = Path(__file__).with_name("options.py")


class OptionsTest(unittest.TestCase):
    def test_values_with_spaces_and_regex_characters_arrive_unchanged(self):
        want = {"RUN": "^Test(A|B)$/it's \"x\" $(id);`id`", "PACKAGES": "./internal/a ./internal/b", "COUNT": "3", "LINT_ONLY": "checks",
                "SHARD": "2", "SHARDS": "5"}
        text = " ".join(f"{name}={shlex.quote(value)}" for name, value in want.items())
        self.assertEqual(options.parse(text), want)
        done = subprocess.run([sys.executable, SCRIPT, "printenv", "RUN", "PACKAGES"], env=dict(os.environ, OPTIONS=text),
                              capture_output=True, text=True, check=True)
        self.assertEqual(done.stdout, f"{want['RUN']}\n{want['PACKAGES']}\n")

    def test_nothing_set_changes_nothing(self):
        self.assertEqual(options.parse(""), {})

    def test_refusals(self):
        for text in ("PATH=/tmp", "RUN", "RUN=", "RUN=a RUN=b", "COUNT=0", "COUNT=x", "LINT_ONLY=2", "SHARD=1", "SHARDS=2",
                     "SHARD=3 SHARDS=2", "PACKAGES=-exec=sh", "PACKAGES='./a -x'", "RUN='unclosed"):
            with self.subTest(text=text), self.assertRaises(ValueError):
                options.parse(text)
        done = subprocess.run([sys.executable, SCRIPT, "true"], env=dict(os.environ, OPTIONS="PATH=x"), capture_output=True, text=True)
        self.assertEqual(done.returncode, 64)


if __name__ == "__main__":
    unittest.main()
