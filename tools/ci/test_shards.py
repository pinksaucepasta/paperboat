"""shards.py: every package and matrix cell lands in exactly one shard.
Run: python3 tools/ci/test_shards.py"""
import re, sys, unittest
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


if __name__ == "__main__":
    unittest.main()
