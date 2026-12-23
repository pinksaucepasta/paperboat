"""Tests for status_alive: two bad answers make one issue, a good one closes it, and a stranger's issue of the same title changes nothing."""
import contextlib, io, json, sys, unittest, urllib.error
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import status_alive as s  # noqa: E402


class StatusAliveTest(unittest.TestCase):
    def alive(self, *answers):
        left, waits = list(answers), []

        def read(url):
            answer = left.pop(0)
            if isinstance(answer, Exception):
                raise answer
            return answer
        with contextlib.redirect_stdout(io.StringIO()):
            return s.alive("https://status.example.test", read, waits.append), waits

    def calls(self, ok, *issues):
        made = []

        def gh(*args):
            made.append(args)
            self.assertTrue(args[0] == "issue" or "creator=github-actions%5Bbot%5D" in args[1])
            return json.dumps([list(issues)])
        s.report("o/r", ok, gh)
        return [a[1:3] for a in made if a[0] == "issue"]

    def test_only_two_bad_answers_in_a_row_count(self):
        self.assertEqual(self.alive(30), (True, []))
        self.assertEqual(self.alive(urllib.error.URLError("x"), 30), (True, [60]))
        self.assertEqual(self.alive(4000, 4060), (False, [60]))
        self.assertEqual(self.alive(KeyError("page"), TimeoutError()), (False, [60]))

    def test_one_issue_until_it_is_back(self):
        mine, other = {"number": 7, "title": s.TITLE}, {"number": 8, "title": "main is red: test"}
        self.assertEqual(self.calls(False, other), [("create", "--repo")])
        self.assertEqual(self.calls(False, mine, other), [])
        self.assertEqual(self.calls(True, mine, other), [("close", "7")])
        self.assertEqual(self.calls(True, other), [])


if __name__ == "__main__":
    unittest.main()
