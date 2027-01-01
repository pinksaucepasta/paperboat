"""Which checks a pull request gets (.github/pr_changes.py)."""
from pathlib import Path
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import pr_changes

ROOT = Path(__file__).resolve().parents[2]


class Plan(unittest.TestCase):
    def test_only_what_is_touched(self):
        for paths, go, web, app in [
            (["relay/a.go"], '["relay"]', "[]", False),
            (["README.md"], "[]", "[]", False),
            (["console/app/page.tsx"], "[]", '["console"]', False),
            (["server/docs/openapi.json"], '["server"]', '["console", "admin"]', False),
            (["cli/appcore/x.go"], '["cli"]', "[]", True),
        ]:
            with self.subTest(paths=paths):
                got = pr_changes.plan(paths, ROOT)
                self.assertEqual((got["go"], got["web"], bool(got["app"])), (go, web, app))

    def test_shared_code_and_the_checks_themselves_run_everything(self):
        for path in ("shared/a.go", ".github/workflows/pr.yml", "tools/ci/job.sh"):
            got = pr_changes.plan([path], ROOT)
            self.assertEqual(got["go"].count(","), len(pr_changes.GO) - 1, path)


if __name__ == "__main__":
    unittest.main()
