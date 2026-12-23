"""Exercise the gate's smoke prerequisite with isolated repo/tool fixtures."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest


GATE = Path(__file__).resolve().parents[2] / "tools" / "gate.sh"


class SmokePrerequisiteTest(unittest.TestCase):
    def run_gate(self, checklist, smoke=None, go_status=0, history=(), runtime_changed=True, runtime_path="cli/runtime.go",
                 results=True):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "tools/device-smoke").mkdir(parents=True)
            shutil.copy2(GATE.parent / "device-smoke/dev_targets.py", root / "tools/device-smoke/dev_targets.py")
            (root / "targets.json").write_text("{}")
            if results:
                (root / "tools/device-smoke/results").mkdir(parents=True)
            (root / "console").mkdir()
            (root / "admin").mkdir()
            (root / "cli").mkdir()
            (root / "bin").mkdir()
            (root / "deploy").mkdir()
            for name in ("check_domains", "check_doc_links", "check_doc_envvars", "check_migrations", "check_server_deployed",
                         "check_duplicate_packages", "check_preview_word", "pg_test_exec"):
                (root / f"tools/{name}.py").write_text("")
                (root / f"tools/test_{name}.py").write_text(
                    "import unittest\n\nclass Fixture(unittest.TestCase):\n    def test_ok(self):\n        pass\n")
            (root / "tools/quick-update").mkdir()
            (root / "tools/quick-update/test_fixture.py").write_text(
                "import unittest\n\nclass Fixture(unittest.TestCase):\n    def test_ok(self):\n        pass\n")
            (root / "deploy/test_fixture.py").write_text(
                "import unittest\n\nclass Fixture(unittest.TestCase):\n    def test_ok(self):\n        pass\n")
            shutil.copy2(GATE, root / "tools/gate.sh")
            # Every tool the gate calls is stubbed here; a missing stub fails every gate assertion at once.
            (root / "tools/check-shared-imports.sh").write_text("#!/bin/sh\nexit 0\n")
            (root / "tools/check-shared-imports.sh").chmod(0o755)
            for name in ("verify-source-policy.sh", "verify-static-analysis.sh", "verify-go-version.sh", "go-ensure.sh"):
                (root / "tools" / name).write_text("#!/bin/sh\nexit 0\n")
                (root / "tools" / name).chmod(0o755)
            (root / "CHECKLIST.md").write_text(checklist)
            if smoke is not None:
                (root / "tools/device-smoke/results/smoke.json").write_text(json.dumps(smoke))
            for index, previous in enumerate(history):
                (root / f"tools/device-smoke/results/previous-{index}.json").write_text(json.dumps(previous))
            scripts = {
                "go": f"#!/bin/sh\nexit {go_status}\n",
                "bun": "#!/bin/sh\nexit 0\n",
                "rg": "#!/bin/sh\nexit 0\n",
                "git": """#!/bin/sh
case "$1" in
  merge-base) echo base;;
  log) echo abc1234;;
  ls-tree)
    case "$2" in HEAD|base|abc1234) echo '040000 tree fixture-runtime cli';; *) exit 1;; esac;;
  diff) if [ "$2" = --quiet ]; then exit 0; fi; echo cli/runtime.go;;
  rev-parse)
    if [ "$2" = --verify ] && [ "$3" != 'abc1234^{commit}' ]; then exit 1; fi
    echo abc1234;;
  *) exit 1;;
esac
""",
            }
            scripts["git"] = scripts["git"].replace("cli/runtime.go", runtime_path)
            for name, source in scripts.items():
                path = root / "bin" / name
                path.write_text(source)
                path.chmod(0o755)
            if not runtime_changed:
                scripts["git"] = scripts["git"].replace("echo cli/runtime.go", "echo .github/workflows/release.yml")
                (root / "bin/git").write_text(scripts["git"])
            env = dict(os.environ, PATH=f"{root / 'bin'}:{os.environ['PATH']}", PB_DEV_TARGETS_FILE=str(root / "targets.json"))
            return subprocess.run(["bash", str(root / "tools/gate.sh")], env=env,
                                  capture_output=True, text=True, timeout=10)

    def test_runtime_push_requires_head_smoke_independent_of_checklist(self):
        for cells, runtime_path in [("[ ] | [ ] | [ ]", "shared/connectorprotocol/session.go"),
                                    ("[!] | [ ] | [ ]", "cli/runtime.go"),
                                    ("[x] | [x] | [x]", "cli/runtime.go")]:
            with self.subTest(cells=cells, runtime_path=runtime_path):
                result = self.run_gate(f"## F1. Install\n| F1-01 | Install | {cells} | |\n",
                                       runtime_path=runtime_path)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("no smoke result for build dev-abc1234", result.stdout)

    def test_every_historical_pass_must_pass_on_head(self):
        history = [
            {"expect_version": "dev-older", "results": [{"id": "ssh", "status": "PASS"}]},
            {"expect_version": "dev-old", "results": [{"id": "exec", "status": "PASS"},
                                                       {"id": "ssh", "status": "FAIL"}]},
        ]
        for version, results, expected in [
            ("dev-wrong", [{"id": "ssh", "status": "PASS"}, {"id": "exec", "status": "PASS"}], 1),
            ("dev-abc1234", [{"id": "exec", "status": "PASS"}], 1),
            ("dev-abc1234", [{"id": "ssh", "status": "FAIL"}, {"id": "exec", "status": "PASS"}], 1),
            ("dev-abc1234", [{"id": "ssh", "status": "PASS"}, {"id": "exec", "status": "PASS"},
                             {"id": "new-check", "status": "FAIL"}], 0),
        ]:
            with self.subTest(version=version, results=results):
                result = self.run_gate("", {"expect_version": version, "results": results}, history=history)
                self.assertEqual(result.returncode, expected, result.stdout + result.stderr)

    def test_checkout_without_local_results_skips_device_smoke(self):
        result = self.run_gate("", results=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn("skipped: no configured local smoke receipts", result.stdout)

    def test_nonruntime_changes_do_not_require_device_smoke(self):
        result = self.run_gate("", runtime_changed=False)
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_same_source_focused_receipts_preserve_checks_and_failures(self):
        history = [{"expect_version": "dev-abc1234", "results": [
            {"id": "same-build", "status": "PASS"}]}]
        for results, expected in [([], 0), ([{"id": "same-build", "status": "FAIL"}], 1)]:
            with self.subTest(results=results):
                result = self.run_gate("", {"expect_version": "dev-abc1234", "results": results},
                                       history=history)
                self.assertEqual(result.returncode, expected, result.stdout + result.stderr)

    def test_module_failure_blocks_push_with_passing_smoke(self):
        result = self.run_gate("", {"expect_version": "dev-abc1234", "results": []}, go_status=1)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("FAIL: cli", result.stdout)


if __name__ == "__main__":
    unittest.main()
