"""The agreement check (.github/workflows/cla.yml): the template as it is stays red, ticked it passes."""
import json
import os
from pathlib import Path
import subprocess
import textwrap
import unittest


ROOT = Path(__file__).resolve().parents[2]
WORKFLOW = (ROOT / ".github/workflows/cla.yml").read_text()
TEMPLATE = (ROOT / ".github/pull_request_template.md").read_text()
SCRIPT = textwrap.dedent(WORKFLOW.split("run: |\n", 1)[1])


def passes(body):
    result = subprocess.run(["bash", "-e", "-c", SCRIPT], env={**os.environ, "BODY": body},
                            capture_output=True, text=True, timeout=30)
    return result.returncode == 0


class AgreementCheckTest(unittest.TestCase):
    def test_only_the_ticked_box_passes(self):
        ticked = TEMPLATE.replace("- [ ] I have read", "- [x] I have read")
        self.assertNotEqual(ticked, TEMPLATE, "the template has no agreement box")
        for body, want in [(TEMPLATE, False), (ticked, True), (ticked.replace("\n", "\r\n"), True),
                           (ticked.replace("[x]", "[X]"), True), ("", False),
                           (ticked.replace("I agree to it.", "I agree to it.  "), True),
                           (ticked.replace("I agree to it.", "I agree to it. Actually no."), False), ("- [x] I agree to something else.", False),
                           ("> " + ticked.strip().splitlines()[-1], False), ('$(exit 0) "`true`"', False)]:
            with self.subTest(body=body[-80:]):
                self.assertEqual(passes(body), want)

    def test_the_check_is_required_and_has_no_rights(self):
        rules = json.loads((ROOT / ".github/rulesets/main.json").read_text())["rules"]
        required = next(r for r in rules if r["type"] == "required_status_checks")["parameters"]["required_status_checks"]
        self.assertIn("CLA", [check["context"] for check in required])
        # The target branch's workflow runs, so a pull request cannot edit its own check; a job condition that names
        # another event would skip the job, which counts as passed.
        self.assertIn("\n  pull_request_target:\n", WORKFLOW)
        self.assertNotIn("\n  pull_request:\n", WORKFLOW)
        self.assertIn("github.event_name == 'pull_request_target'", WORKFLOW)
        self.assertIn("\npermissions: {}\n", WORKFLOW)
        self.assertNotIn("uses:", WORKFLOW)
        self.assertNotIn("secrets.", WORKFLOW)


if __name__ == "__main__":
    unittest.main()
