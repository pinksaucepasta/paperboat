"""The CircleCI jobs as CircleCI expands them (matrices), and that `gate` and `skip-audit` wait for every one they must.
Run: python3 tools/ci/test_circle.py"""
import itertools
import re
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import reuse  # noqa: E402
import yaml  # installed by the policy job (tools/ci/job.sh); a missing module must fail, not skip

CONFIG = Path(__file__).resolve().parents[2] / ".circleci/continue.yml"


def jobs(workflow):
    """{job name: its parameters} of a workflow of continue.yml, and {matrix alias: [job names]}."""
    found, aliases = {}, {}
    for entry in yaml.safe_load(CONFIG.read_text())["workflows"][workflow]["jobs"]:
        (kind, settings), = entry.items()
        matrix = settings.pop("matrix", None)
        if not matrix:
            found[settings.get("name", kind)] = settings
            continue
        keys = list(matrix["parameters"])
        for values in itertools.product(*matrix["parameters"].values()):
            name, chosen = settings["name"], dict(zip(keys, values))
            for key, value in chosen.items():
                name = name.replace(f"<< matrix.{key} >>", value)
            assert "<<" not in name and name not in found, name
            found[name] = {**settings, **chosen, "name": name}
            aliases.setdefault(matrix["alias"], []).append(name)
    return found, aliases


def required(workflow, job):
    """The job names `job` waits for, its aliases expanded."""
    found, aliases = jobs(workflow)
    names = []
    for name in found[job]["requires"]:
        names += aliases.get(name, [name])
    assert len(names) == len(set(names)) and set(names) <= set(found), names
    return set(names)


class WaitingTest(unittest.TestCase):
    def test_gate_waits_for_every_job(self):
        for workflow in ("test", "skip"):
            self.assertEqual(required(workflow, "gate"), set(jobs(workflow)[0]) - {"gate"}, workflow)

    def test_the_skip_audit_waits_for_every_go_module_job(self):
        go = {name for name, job in jobs("test")[0].items() if job.get("job") in ("shared", "cli", "relay", "edge", "helper", "server")}
        self.assertEqual(required("test", "skip-audit"), go)

    def test_a_matrix_of_shards_has_every_shard(self):
        for alias, names in jobs("test")[1].items():
            if alias.endswith("-shards"):
                count = int(jobs("test")[0][names[0]]["shards"])
                self.assertEqual([re.search(r"\d+$", n)[0] for n in names], [str(n) for n in range(1, count + 1)], alias)

    def test_github_runs_the_same_linux_jobs_with_the_same_settings(self):
        """LINUX_TESTS chooses who runs them (tools/README.md): neither list may drift from the other."""
        circle = {name: {key: job[key] for key in ("job", "lint", "shard", "shards", "test") if key in job}
                  for name, job in jobs("test")[0].items() if name not in ("gate", "skip-audit")}  # skip-audit is a job of its own in test.yml
        github = [reuse.linux_job(name) for name in reuse.LINUX_JOBS]
        self.assertEqual({cell["name"]: {k: v for k, v in cell.items() if k != "name"} for cell in github}, circle)
        self.assertEqual(len(github), len(circle))


if __name__ == "__main__":
    unittest.main()
