#!/usr/bin/env python3
"""Tests for gate: waits for every CircleCI job, fails on a failed job, a missing gate, no pipeline and a timeout."""
import json, os, re, subprocess, sys, unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import gate  # noqa: E402
import yaml  # installed by the policy job (tools/ci/job.sh)  # noqa: E402


def api(statuses=(), runs=()):
    def fetch(path):
        if "/status" in path:
            return json.dumps({"statuses": [{"context": c, "state": s} for c, s in statuses]})
        return json.dumps({"check_runs": [{"name": n, "status": st, "conclusion": c, "app": {"slug": "circleci"}} for n, st, c in runs]})
    return fetch


class Gate(unittest.TestCase):
    def run_gate(self, answers, timeout=600, start_wait=120):
        """Each poll answers with the next fetch; the clock advances one minute per poll."""
        clock = [0]
        polls = iter(answers)
        last = [None]
        def fetch(path):
            if "/status" in path:
                last[0] = next(polls, last[0])
            return last[0](path)
        argv = ["--repo", "o/r", "--sha", "abc", "--timeout", str(timeout), "--start-wait", str(start_wait)]
        return gate.main(argv, fetch=fetch, now=lambda: clock[0], sleep=lambda s: clock.__setitem__(0, clock[0] + 60))

    def test_green_when_every_job_and_the_gate_passed_as_statuses(self):
        done = api(statuses=[("ci/circleci: shared", "success"), ("ci/circleci: gate", "success")])
        self.assertEqual(self.run_gate([api(statuses=[("ci/circleci: shared", "pending")]), done]), 0)

    def test_green_as_check_runs_too(self):
        self.assertEqual(self.run_gate([api(runs=[("ci/circleci: cli", "completed", "success"), ("ci/circleci: gate", "completed", "success")])]), 0)

    def test_a_failed_job_fails_once_the_others_finished_and_names_it(self):
        self.assertEqual(self.run_gate([api(statuses=[("ci/circleci: cli", "failure"), ("ci/circleci: server", "pending")]),
                                        api(statuses=[("ci/circleci: cli", "failure"), ("ci/circleci: server", "success")])]), 1)
        jobs = gate.circle_jobs("o/r", "abc", api(statuses=[("ci/circleci: cli", "failure"), ("other", "success")]))
        self.assertEqual(jobs, {"ci/circleci: cli": "failure"})

    def test_all_jobs_green_but_no_gate_yet_keeps_waiting_then_times_out(self):
        self.assertEqual(self.run_gate([api(statuses=[("ci/circleci: shared", "success")])], timeout=300), 1)

    def test_no_circleci_job_at_all_fails_after_the_start_wait(self):
        self.assertEqual(self.run_gate([api(statuses=[("something else", "success")])], timeout=3600, start_wait=120), 1)

    def test_a_failing_api_is_retried(self):
        def broken(path):
            raise OSError("rate limited")
        self.assertEqual(self.run_gate([broken, api(statuses=[("ci/circleci: gate", "success")])]), 0)

    def test_paginated_output_is_read_page_by_page_even_when_a_string_holds_braces(self):
        def fetch(path):
            if "/status" in path:
                return json.dumps({"statuses": [{"context": "ci/circleci: a", "state": "success"}]}) + "\n" + json.dumps({"statuses": [{"context": "ci/circleci: b", "state": "pending"}]})
            return json.dumps({"check_runs": [{"name": "x", "output": {"summary": "a }{ b\nline"}}]}) + json.dumps({"check_runs": []})
        self.assertEqual(gate.circle_jobs("o/r", "abc", fetch), {"ci/circleci: a": "success", "ci/circleci: b": "pending"})

    def test_cancelled_or_errored_counts_as_failure(self):
        jobs = gate.circle_jobs("o/r", "abc", api(statuses=[("ci/circleci: a", "error")], runs=[("ci/circleci: b", "completed", "cancelled")]))
        self.assertEqual(set(jobs.values()), {"failure"})

    def test_without_circleci_only_the_inherited_run_counts(self):
        def runs(conclusion):
            return lambda path: json.dumps({"workflow_runs": [{"status": "completed", "conclusion": conclusion}]}) if "/actions/" in path else self.fail(path)
        argv = ["--repo", "o/r", "--sha", "abc", "--no-circleci"]
        self.assertEqual(gate.main(argv, fetch=runs("failure")), 0)
        self.assertEqual([gate.main([*argv, "--inherit", "def"], fetch=runs(c)) for c in ("success", "failure")], [0, 1])

    def test_an_inherited_run_must_pass_too(self):
        def answers(status, conclusion, gate="success"):
            circle = api(statuses=[("ci/circleci: gate", gate)])
            runs = [] if status is None else [{"status": status, "conclusion": conclusion}]
            return lambda path: json.dumps({"workflow_runs": runs}) if "/actions/workflows/" in path else circle(path)
        def run(*polls):
            clock, left, now = [0], list(polls), [None]
            def fetch(path):
                if "/status" in path:
                    now[0] = left.pop(0) if left else now[0]
                return now[0](path)
            return gate.main(["--repo", "o/r", "--sha", "abc", "--timeout", "300", "--inherit", "def"], fetch=fetch,
                                now=lambda: clock[0], sleep=lambda s: clock.__setitem__(0, clock[0] + 60))
        self.assertEqual(run(answers("in_progress", None), answers("completed", "success")), 0)
        self.assertEqual(run(answers("completed", "failure")), 1)
        self.assertEqual(run(answers(None, None)), 1)
        self.assertEqual(run(answers("in_progress", None)), 1)
        self.assertEqual(run(answers("completed", "success", gate="failure")), 1)


class MainCi(unittest.TestCase):
    """The release gate reads only the CI check run of the commit's run on main."""
    SUITES = {"check_suites": [{"id": 1, "head_branch": "main"}, {"id": 2, "head_branch": "ci/copy"}, {"id": 3, "head_branch": None}]}

    def state(self, *runs):
        run = lambda id, suite, conclusion, name="CI": {"id": id, "name": name, "check_suite": {"id": suite}, "conclusion": conclusion}
        fetch = lambda path: json.dumps(self.SUITES if "check-suites" in path else {"check_runs": [run(*r) for r in runs]})
        return gate.main_ci_state("o/r", "abc", fetch)

    def test_a_cancelled_copy_on_another_branch_does_not_decide(self):
        self.assertEqual(self.state((10, 1, "success"), (20, 2, "cancelled")), "success")
        self.assertEqual(self.state((10, 1, "failure"), (20, 2, "success")), "failure")

    def test_a_missing_or_running_main_run_is_not_success(self):
        self.assertEqual(self.state((20, 2, "success"), (30, 3, "success")), "missing")
        self.assertEqual(self.state(), "missing")
        self.assertEqual(self.state((10, 1, None)), "pending")
        self.assertEqual(self.state((10, 1, "success", "other")), "missing")  # only the check named CI

    def test_the_newest_run_on_main_wins(self):
        self.assertEqual(self.state((10, 1, "failure"), (11, 1, "success")), "success")

    def test_the_flag_prints_the_state_and_a_failed_read_raises(self):
        import contextlib, io
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            gate.main(["--repo", "o/r", "--sha", "abc", "--main-ci-state"], fetch=lambda p: json.dumps(self.SUITES if "check-suites" in p else {"check_runs": []}))
        self.assertEqual(out.getvalue().strip(), "missing")
        def broken(path):
            raise OSError("rate limited")
        with self.assertRaises(OSError):  # the release step fails closed on a failed read
            gate.main(["--repo", "o/r", "--sha", "abc", "--main-ci-state"], fetch=broken)


class MainRed(unittest.TestCase):
    def test_every_result_but_success_and_skipped_keeps_the_issue_open(self):
        action = yaml.safe_load((Path(__file__).resolve().parents[2] / ".github/actions/notify-main-red/action.yml").read_text())
        line = next(line for line in action["runs"]["steps"][0]["run"].splitlines() if line.startswith("failed="))
        needs = {name: {"result": name} for name in ("success", "skipped", "failure", "cancelled", "timed_out")}
        done = subprocess.run(["bash", "-ec", line + '; echo "$failed"'], env={**os.environ, "NEEDS_JSON": json.dumps(needs)}, capture_output=True, text=True, check=True)
        self.assertEqual(done.stdout.split("\n")[:-1], [f"- {name}: {name}" for name in ("failure", "cancelled", "timed_out")])


class PinnedPackages(unittest.TestCase):
    def test_jobs_install_npm_packages_by_exact_version(self):
        """An unpinned package runs whatever was published last, beside the job's secrets."""
        root, unpinned = Path(__file__).resolve().parents[2], []
        for path in [*root.glob(".github/workflows/*.yml"), *root.glob(".circleci/*.yml"), root / "tools/ci/job.sh"]:
            for line in path.read_text().splitlines():
                install = re.search(r"\bnpm (?:install|i) (.*)", line)
                words = re.sub(r'--prefix \S+', "", install[1]).split() if install else []
                unpinned += [f"{path.name}: {w}" for w in words if not w.startswith("-") and not re.search(r".@\d+\.\d+\.\d+$", w)]
        self.assertEqual(unpinned, [])


if __name__ == "__main__":
    unittest.main()
