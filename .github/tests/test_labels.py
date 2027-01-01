"""Every top-level folder gets an area label, and every label the labeler sets exists in labels.tsv."""
from pathlib import Path
import subprocess
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]


class LabelsTest(unittest.TestCase):
    def test_every_folder_has_a_label_that_exists(self):
        rules = yaml.safe_load((ROOT / ".github/labeler.yml").read_text())
        known = {line.split("\t")[0] for line in (ROOT / ".github/labels.tsv").read_text().splitlines() if not line.startswith("#")}
        self.assertEqual(set(rules) - known, set())
        globs = []
        for rule in rules.values():
            found = rule[0]["changed-files"][0]["any-glob-to-any-file"]
            globs += found if isinstance(found, list) else [found]
        tracked = subprocess.run(["git", "ls-files"], cwd=ROOT, capture_output=True, text=True, check=True).stdout.splitlines()
        folders = {path.split("/")[0] for path in tracked if "/" in path}
        self.assertEqual(folders - {glob.split("/")[0] for glob in globs}, set())


if __name__ == "__main__":
    unittest.main()
