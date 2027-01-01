#!/usr/bin/env python3
"""Tests for flaky_issues: one issue per flaky test, a comment on an open one, CircleCI artifacts found through the commit's statuses."""
import json, sys, tempfile, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import flaky_issues  # noqa: E402

REC = {"test": "m/p.TestA", "package": "m/p", "attempts": 1, "output": "boom\n~~~\n", "url": "https://example.test/run/1", "commit": "abc"}


class FakeGh:
    """A repository of open issues {number: title}; `create` adds one and prints its URL, `others` are opened by another run meanwhile."""
    def __init__(self, open_issues=(), others=()):
        self.issues, self.calls, self.others = {i["number"]: i["title"] for i in open_issues}, [], list(others)

    def __call__(self, *args, stdin=None):
        self.calls.append((args, stdin))
        if args[:2] == ("issue", "list"):
            return json.dumps([{"number": n, "title": t} for n, t in self.issues.items()])
        if args[:2] == ("issue", "create"):
            number = max(list(self.issues) + [100]) + 1
            self.issues[number] = args[args.index("--title") + 1]
            for other in self.others:  # another run's issue of the same title, opened between our list and our list-again
                self.issues[other] = self.issues[number]
            return f"https://example.test/o/r/issues/{number}\n"
        if args[:2] == ("issue", "close"):
            del self.issues[int(args[2])]
        return ""


class Flaky(unittest.TestCase):
    def test_a_new_flaky_test_opens_an_issue_named_after_it_once_per_run(self):
        gh = FakeGh()
        self.assertEqual(flaky_issues.report("o/r", [REC, dict(REC, url="x")], gh), ["flaky test: m/p.TestA"])
        create = [c for c in gh.calls if c[0][:2] == ("issue", "create")]
        self.assertEqual(len(create), 1)
        self.assertIn("flaky test: m/p.TestA", create[0][0])
        self.assertIn("https://example.test/run/1", create[0][1])
        self.assertNotIn("~~~\n~~~", create[0][1])  # the output's own fence cannot close ours

    def test_an_open_issue_of_the_same_title_gets_a_comment_not_a_new_issue(self):
        gh = FakeGh([{"number": 7, "title": "flaky test: m/p.TestA"}, {"number": 8, "title": "flaky test: m/p.TestAB"}])
        flaky_issues.report("o/r", [REC], gh)
        self.assertEqual([c[0][:3] for c in gh.calls if c[0][0] == "issue" and c[0][1] != "list"], [("issue", "comment", "7")])

    def test_two_runs_that_both_create_leave_one_open_issue_the_older_one(self):
        gh = FakeGh(others=[50])  # the other run's issue is older than ours (#101)
        flaky_issues.report("o/r", [REC], gh)
        self.assertEqual(gh.issues, {50: "flaky test: m/p.TestA"})
        self.assertIn(("issue", "close", "101"), [c[0][:3] for c in gh.calls])
        self.assertEqual([c[0][:3] for c in gh.calls if c[0][1] == "comment"], [("issue", "comment", "50")])

    def test_a_duplicate_left_by_overlapping_runs_is_closed_by_the_next_run(self):
        gh = FakeGh([{"number": 50, "title": "flaky test: m/p.TestA"}, {"number": 51, "title": "flaky test: m/p.TestA"}])
        flaky_issues.report("o/r", [REC], gh)
        self.assertEqual(gh.issues, {50: "flaky test: m/p.TestA"})

    def test_a_failing_gh_is_reported_and_the_other_tests_still_go(self):
        calls = []
        def gh(*args, stdin=None):
            calls.append(args)
            if "TestA" in " ".join(args) and args[1] != "list":
                raise OSError("rate limited")
            return "https://example.test/o/r/issues/9" if args[1] == "create" else "[]"
        self.assertEqual(flaky_issues.report("o/r", [REC, dict(REC, test="m/p.TestB")], gh), ["flaky test: m/p.TestB"])

    def test_directory_records_read_every_flaky_jsonl_and_skip_garbage(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / "a" / "flaky").mkdir(parents=True)
            (Path(d) / "a" / "flaky" / "flaky.jsonl").write_text(json.dumps(REC) + "\nnot json\n[]\n")
            self.assertEqual(flaky_issues.directory_records([d]), [REC])

    def test_circle_artifacts_are_found_through_the_commit_statuses(self):
        wf = "78153a7f-4443-4cb1-8513-40a9077d8dd3"
        statuses = {"statuses": [{"context": "ci/circleci: cli", "target_url": f"https://app.example.test/workflow/{wf}/job/x"},
                                 {"context": "other", "target_url": "https://example.test/workflow/" + "0" * 36 + "/job/y"}]}
        def fetch(url):
            if url.endswith(f"/workflow/{wf}"):
                return json.dumps({"project_slug": "circleci/o/p"})
            if url.endswith(f"/workflow/{wf}/job"):
                return json.dumps({"items": [{"job_number": 5}, {"name": "gate"}, {"job_number": 6, "status": "not_run"}]})
            if url.endswith("/project/circleci/o/p/5/artifacts"):
                return json.dumps({"items": [{"path": "gotest-events/cli/main.jsonl", "url": "u0"}, {"path": "flaky/flaky.jsonl", "url": "u1"}]})
            if url == "u1":
                return json.dumps(REC) + "\n"
            raise AssertionError(url)
        self.assertEqual(flaky_issues.circle_records("o/r", "abc", fetch, lambda *a: json.dumps(statuses)), [REC])


if __name__ == "__main__":
    unittest.main()
