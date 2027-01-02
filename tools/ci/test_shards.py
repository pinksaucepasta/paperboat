"""shards.py: every package and matrix cell lands in exactly one shard.
Run: python3 tools/ci/test_shards.py"""
import os, re, subprocess, sys, tempfile, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import shards  # noqa: E402
import test_circle  # noqa: E402


class Split(unittest.TestCase):
    def test_every_package_lands_in_exactly_one_shard_and_the_load_is_balanced(self):
        weight = {f"./p{i}": w for i, w in enumerate([300, 200, 120, 100, 90, 80, 60, 50, 40, 30, 20, 10])}
        result = shards.split(weight, 5)
        self.assertEqual(sorted(p for _, pkgs in result for p in pkgs), sorted(weight))
        self.assertEqual(sum(s for s, _ in result), sum(weight.values()))
        self.assertLessEqual(max(s for s, _ in result), max(weight.values()))  # no shard is worse than the biggest package alone

    def test_fewer_packages_than_shards_make_fewer_shards(self):
        self.assertEqual(len(shards.split({"./a": 1, "./b": 2}, 5)), 2)


class E2EShards(unittest.TestCase):
    def go_cells(self):
        """The update-matrix cells of server/ee/e2e/e2e_update_matrix_test.go: paths all = P1-P3, none = P1,P2, else the list."""
        source = (shards.ROOT / "server/ee/e2e/e2e_update_matrix_test.go").read_text()
        cells = set()
        for match in re.finditer(r'\{id: "(S\w+)", name: "(\w+)"[^\n]*', source):
            state, name, text = match.group(1), match.group(2), match.group(0)
            paths = ["P1", "P2", "P3"] if "paths: all" in text else re.findall(r'"(P\d)"', text.split("paths:")[1]) if "paths:" in text else ["P1", "P2"]
            cells |= {f"{state}_{name}_{p}" for p in paths}
        return cells

    def test_the_weights_name_exactly_the_cells_of_the_go_test(self):
        self.assertEqual(set(shards.E2E_CELLS), self.go_cells(), "update E2E_CELLS in tools/ci/shards.py (a cell no shard runs is not tested)")

    def test_every_cell_runs_in_exactly_one_shard_and_the_longest_cell_is_alone(self):
        plan = shards.e2e_shards(shards.E2E_SHARDS)
        placed = sorted(c for _, cells, _ in plan for c in cells)
        self.assertEqual(placed, sorted(shards.E2E_CELLS))
        longest = max(shards.E2E_CELLS, key=shards.E2E_CELLS.get)
        self.assertIn([longest], [cells for _, cells, _ in plan])
        self.assertLessEqual(max(s for s, _, _ in plan), shards.E2E_CELLS[longest])  # no other shard is the long pole

    def test_every_end_to_end_test_runs_in_a_job_of_the_full_run(self):
        tests = {name for file in (shards.ROOT / "server/ee/e2e").glob("*_test.go") for name in re.findall(r"^func (TestE2E\w+)\(", file.read_text(), re.M)}
        jobs = {job["test"] for job in test_circle.jobs("test")[0].values() if job.get("job") == "e2e" and "test" in job}
        # TestE2EUpdateMatrix is the e2e shards; the server and the proxy are programs the tests start, not tests.
        self.assertEqual(tests - {"TestE2EUpdateMatrix", "TestE2EServe", "TestE2EProxy"}, jobs, "give the test a job in .circleci/continue.yml")


class NoPackages(unittest.TestCase):
    """A run that tested nothing is red, unless the package list was given by hand. `go` is a stand-in whose `go list` fails or finds nothing."""

    def run_script(self, *command, listing, cwd=".", **env):
        with tempfile.TemporaryDirectory() as home:
            go = Path(home, ".local/go9.9.9/bin/go")
            go.parent.mkdir(parents=True)
            go.write_text(f'#!/bin/sh\ncase $1 in env) echo go9.9.9 ;; version) echo go9.9.9 ;; list) {listing} ;; *) echo "ran go $1"; exit 3 ;; esac\n')
            go.chmod(0o755)
            clean = {k: v for k, v in os.environ.items() if k not in ("RUN", "PACKAGES", "SHARD", "SHARDS", "RUNNER_OS", "GITHUB_ACTIONS", "CIRCLECI")}
            done = subprocess.run([str(shards.ROOT / command[0]), *command[1:]], cwd=shards.ROOT / cwd, capture_output=True, text=True, timeout=60,
                                  env={**clean, "HOME": home, "GO_VERSION": "9.9.9", "RUNNER_TEMP": home, "JOB_NAME": "test-no-packages", **env})
        self.assertNotIn("ran go", done.stdout + done.stderr)
        return done.returncode, done.stdout + done.stderr

    def test_a_failing_go_list_and_an_empty_shard_are_red_and_an_empty_list_by_hand_is_not(self):
        platform = {"command": ("tools/ci/job.sh", "platform"), "MODULE": "cli", "SHARED_STEPS": "false"}
        windows = {"command": ("tools/ci/windows-test.sh",), "cwd": "cli"}
        linux = {"command": ("tools/ci/job.sh", "relay")}
        half = {"SHARD": "1", "SHARDS": "2"}
        for name, listing, run, code, words in (
                ("platform, go list fails", "exit 1", {**platform, **half}, 1, "go list failed"),
                ("platform, empty half", ":", {**platform, **half}, 1, "has no test packages"),
                ("platform, by hand", ":", {**platform, "PACKAGES": "./x"}, 0, "no test packages"),
                ("windows, go list fails", "exit 1", {**windows, **half, "PACKAGES": "./x"}, 1, "go list failed"),
                ("windows, empty half", ":", {**windows, **half, "PACKAGES": "./x"}, 1, "has no test packages"),
                ("windows, by hand", ":", {**windows, "PACKAGES": "./x"}, 0, "no test packages"),
                ("linux, go list fails", "exit 1", {**linux, "PACKAGES": "./x"}, 1, "go list failed"),
                ("linux, by hand", ":", {**linux, "PACKAGES": "./x"}, 0, "no test packages")):
            with self.subTest(name):
                run = dict(run)
                got, output = self.run_script(*run.pop("command"), listing=listing, **run)
                self.assertEqual(got, code, output)
                self.assertIn(words, output)


if __name__ == "__main__":
    unittest.main()
