import importlib.util, re, unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location("ci_shards", Path(__file__).with_name("ci-shards.py"))
shards = importlib.util.module_from_spec(spec)
spec.loader.exec_module(shards)


class Split(unittest.TestCase):
    def test_every_package_lands_in_exactly_one_shard_and_the_load_is_balanced(self):
        weight = {f"./p{i}": w for i, w in enumerate([300, 200, 120, 100, 90, 80, 60, 50, 40, 30, 20, 10])}
        result = shards.split(weight, 5)
        placed = sorted(p for _, pkgs in result for p in pkgs)
        self.assertEqual(placed, sorted(weight))
        seconds = [s for s, _ in result]
        self.assertEqual(sum(seconds), sum(weight.values()) + shards.FIRST_SHARD_OVERHEAD)
        self.assertLessEqual(max(seconds), max(weight.values()))  # no shard is worse than the biggest package alone
        self.assertLess(result[0][0] - shards.FIRST_SHARD_OVERHEAD, sum(weight.values()) / 5)  # the first shard carries less test time

    def test_a_package_without_a_recorded_weight_uses_the_default(self):
        self.assertEqual(shards.weigh({"./a": 3, "./b": 1}, {"./b": 99}), {"./a": shards.DEFAULT, "./b": 99})

    def test_fewer_packages_than_shards_make_fewer_shards(self):
        self.assertEqual(len(shards.split({"./a": 1, "./b": 2}, 5)), 2)


class E2EShards(unittest.TestCase):
    circle = importlib.util.module_from_spec(importlib.util.spec_from_file_location("ci_shard_circle", Path(__file__).with_name("ci-shard-circle.py")))
    circle.__spec__.loader.exec_module(circle)

    def go_cells(self):
        """The update-matrix cells of server/internal/app/e2e_update_matrix_test.go: paths all = P1-P3, none = P1,P2, else the list."""
        source = (Path(__file__).parent.parent / "server/internal/app/e2e_update_matrix_test.go").read_text()
        cells = set()
        for match in re.finditer(r'\{id: "(S\w+)", name: "(\w+)"[^\n]*', source):
            state, name, text = match.group(1), match.group(2), match.group(0)
            paths = ["P1", "P2", "P3"] if "paths: all" in text else re.findall(r'"(P\d)"', text.split("paths:")[1]) if "paths:" in text else ["P1", "P2"]
            cells |= {f"{state}_{name}_{p}" for p in paths}
        return cells

    def test_the_weights_name_exactly_the_cells_of_the_go_test(self):
        self.assertEqual(set(self.circle.E2E_CELLS), self.go_cells(), "update E2E_CELLS in tools/ci-shard-circle.py (a cell no shard runs is not tested)")

    def test_every_cell_runs_in_exactly_one_shard_and_the_longest_cell_is_alone(self):
        plan = self.circle.e2e_shards(self.circle.E2E_SHARDS)
        placed = sorted(c for _, cells, _ in plan for c in cells)
        self.assertEqual(placed, sorted(self.circle.E2E_CELLS))
        longest = max(self.circle.E2E_CELLS, key=self.circle.E2E_CELLS.get)
        self.assertIn([longest], [cells for _, cells, _ in plan])
        self.assertLessEqual(max(s for s, _, _ in plan), self.circle.E2E_CELLS[longest])  # no other shard is the long pole


if __name__ == "__main__":
    unittest.main()
