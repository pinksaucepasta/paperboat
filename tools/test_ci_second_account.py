#!/usr/bin/env python3
"""Tests for ci_second_account: which jobs go to the second account, what runs there, and that a result counts for one commit only."""
import contextlib, io, json, os, re, sys, unittest
from pathlib import Path
from unittest import mock

import yaml

sys.path.insert(0, str(Path(__file__).resolve().parent))
import ci_gate, ci_reuse, ci_second_account as second  # noqa: E402

SHA, OTHER = "a" * 40, "b" * 40
TEST_YML = (Path(__file__).resolve().parents[1] / ".github/workflows/test.yml").read_text()
LABELS = {**{f"{m} on {os_}": os_ for m in ("shared", "cli") for os_ in ci_reuse.OSES}, "Windows logged-out S4U": "windows-latest", "cli root on macOS": "macos-26",
          **{f"package {t}": on for t, on in ci_reuse.PACKAGES.items()}}


def job(name, conclusion="cancelled", runner=0, steps=(), id=7, label=None):
    return {"id": id, "name": name, "conclusion": conclusion, "runner_id": runner, "steps": list(steps), "labels": [label or LABELS[name]], "run_id": 5, "run_attempt": 1}


class Api:
    """Our run's jobs, their annotations, and the runs of the second account by commit id."""

    def __init__(self, jobs, note="The job was not acquired by Runner of type hosted even after multiple attempts", runs=None):
        self.jobs, self.note, self.runs = jobs, note, runs if runs is not None else {}

    def __call__(self, path):
        if "/annotations" in path:
            return json.dumps([{"message": self.note}])
        if f"{second.REPO}/actions/runs?" in path:
            commit = re.search(r"head_sha=(\w+)", path)[1]
            return json.dumps({"workflow_runs": [r for r in self.runs.values()] if self.runs.get("any") else [r for c, r in self.runs.items() if c == commit]})
        if "/jobs" in path:
            return json.dumps({"jobs": self.jobs})
        return json.dumps({"statuses": [], "check_runs": []})


def done(commit, conclusion="success", **more):
    return {"id": 1, "head_sha": commit, "event": "push", "status": "completed", "conclusion": conclusion, **more}


class Base(unittest.TestCase):
    def setUp(self):  # test.yml of any commit is this checkout's
        real = second.git
        patcher = mock.patch.object(second, "git", lambda *args, **kw: TEST_YML if args[0] == "show" else real(*args, **kw))
        patcher.start()
        self.addCleanup(patcher.stop)

    def id_of(self, name, sha=SHA, **more):
        return second.commit(second.workflow(TEST_YML, "o/r", sha, {**job(name), **more}))


class Which(Base):
    def test_only_a_macos_or_windows_job_that_never_got_a_machine(self):
        unacquired = job("package darwin-arm64")
        others = [job("cli on macos-26", conclusion="failure", runner=3, steps=["x"]), job("cli on macos-26", conclusion="cancelled", runner=3, steps=["x"]),
                  job("cli on macos-26", conclusion="success", runner=3), job("cli root on macOS", conclusion="skipped"), job("package linux-amd64")]
        self.assertEqual(second.unacquired("o/r", [unacquired, *others], Api([])), [unacquired])
        self.assertEqual(second.unacquired("o/r", [unacquired], Api([], note="The operation was canceled.")), [], "a cancelled run is not a missing machine")


class Workflow(Base):
    def test_every_macos_and_windows_job_runs_there_with_its_own_steps_on_the_commit(self):
        jobs = yaml.safe_load(TEST_YML)["jobs"]
        for name, label in LABELS.items():
            if not label.startswith(second.PLATFORMS):
                continue
            with self.subTest(name):
                built = json.loads(second.workflow(TEST_YML, "o/r", SHA, job(name)))
                (job_id, spec), = built["jobs"].items()
                self.assertEqual((built["on"], built["permissions"]), ("push", {"contents": "read"}))
                self.assertFalse({"needs", "if"} & set(spec))
                matrix = spec.get("strategy", {}).get("matrix", {}).get("include", [{}])
                self.assertEqual(len(matrix), 1)
                value = lambda text: re.sub(r"\$\{\{ matrix\.(\w+) \}\}", lambda m: matrix[0][m[1]], text)
                self.assertEqual((value(spec["name"]), value(spec["runs-on"])), (name, label))
                self.assertEqual([s["with"] for s in spec["steps"] if s.get("uses", "").startswith("actions/checkout@")], [{"repository": "o/r", "ref": SHA}])
                for ours, theirs in zip(jobs[job_id]["steps"], spec["steps"], strict=True):
                    self.assertEqual({k: v for k, v in ours.items() if k not in ("with", "run")}, {k: v for k, v in theirs.items() if k not in ("with", "run")})
                    self.assertTrue(theirs.get("run", "").endswith(ours.get("run", "")) and (SHA in theirs["run"]) if "run" in ours else True)

    def test_a_job_that_reads_a_secret_a_variable_or_a_token_is_refused(self):
        for read in ("${{ secrets.X }}", "${{ secrets['X'] }}", "${{ vars.X }}", "${{ github.token }}", "${{ needs.changes.outputs.keys }}"):
            text = TEST_YML.replace("RELEASE_VERSION: 2000.01.01.0", f'RELEASE_VERSION: "{read}"')
            with self.assertRaisesRegex(ValueError, "public repository", msg=read):
                second.workflow(text, "o/r", SHA, job("package darwin-arm64"))


class Tied(Base):
    def test_the_same_job_commit_run_and_attempt_is_one_commit_id_and_any_other_is_another(self):
        name = "package darwin-arm64"
        self.assertEqual(self.id_of(name), self.id_of(name))
        ids = {self.id_of(name), self.id_of(name, sha=OTHER), self.id_of("cli on macos-26"), self.id_of(name, run_id=6), self.id_of(name, run_attempt=2)}
        self.assertEqual(len(ids), 5)

    def test_a_result_counts_for_its_commit_and_is_rejected_for_another(self):
        name = "package darwin-arm64"
        api = Api([], runs={self.id_of(name): done(self.id_of(name))})
        self.assertEqual(second.passed("o/r", SHA, [job(name)], api), {name: "success"})
        self.assertEqual(second.passed("o/r", OTHER, [job(name)], api), {})
        self.assertEqual(second.passed("o/r", SHA, [job("cli on macos-26")], api), {})

    def test_an_answer_that_names_another_commit_or_event_or_did_not_pass_is_no_success(self):
        name, commit = "package darwin-arm64", self.id_of("package darwin-arm64")
        for run in (done(OTHER), done(commit, event="workflow_dispatch"), done(commit, "failure"), done(commit, "cancelled"), done(commit, None, status="in_progress")):
            self.assertEqual(second.passed("o/r", SHA, [job(name)], Api([], runs={"any": run})), {}, run)
        self.assertEqual(second.result(commit, Api([], runs={"any": done(commit)})), "success")

    def test_the_reuse_record_takes_it_for_the_commit_only(self):
        jobs = [job(n) if n == "package darwin-arm64" else job(n, "success", 3) for n in ci_reuse.GROUPS["package"][1]]
        api = Api(jobs, runs={self.id_of("package darwin-arm64"): done(self.id_of("package darwin-arm64"))})
        keys = {"package": "1" * 64}
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ci_reuse.record("o/r", SHA, "5", keys, api, lambda *a: ""), (["package"], []))
            self.assertEqual(ci_reuse.record("o/r", OTHER, "5", keys, api, lambda *a: ""), ([], []))


class Main(Base):
    def run_main(self, jobs, conclusions, timeout=300):
        """The second account answers a pushed commit with the next of `conclusions` (None: still running)."""
        api, pushed, clock = Api(jobs), [], [0]
        def push(*refs):
            pushed.append(refs)
        def sleep(seconds):
            clock[0] += seconds
            for ref in pushed[0]:
                commit = ref.split(":")[0]
                api.runs[commit] = done(commit, conclusions[0], status="completed" if conclusions[0] else "in_progress")
        out = io.StringIO()
        with mock.patch.object(second, "push", push), contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            code = second.main(["--repo", "o/r", "--sha", SHA, "--run-id", "5", "--timeout", str(timeout)], fetch=api, now=lambda: clock[0], sleep=sleep)
        return code, out.getvalue(), pushed

    def test_nothing_is_pushed_when_every_job_got_a_machine(self):
        self.assertEqual(self.run_main([job("cli on macos-26", "failure", 3, ["x"])], [None]), (0, "", []))

    def test_a_group_is_green_when_its_other_jobs_passed_here_and_the_branch_is_deleted(self):
        code, out, pushed = self.run_main([job("package darwin-arm64"), job("package linux-amd64", "success", 3), job("cli on macos-26", "failure", 3, ["x"])], ["success"])
        self.assertEqual((code, out), (0, "package=success\n"))
        commit = self.id_of("package darwin-arm64")
        self.assertEqual(pushed, [(f"{commit}:refs/heads/ci/{commit}",), (f":refs/heads/ci/{commit}",)])

    def test_a_reused_group_skipped_under_its_template_name_does_not_hide_the_result(self):
        jobs = [job("cli on macos-26"), job("package ${{ matrix.target }}", "skipped", label="ubuntu-24.04")]
        self.assertEqual(self.run_main(jobs, ["success"])[:2], (0, "platform=success\n"))

    def test_a_group_with_a_real_failure_a_failed_retry_or_no_answer_is_not_green(self):
        missing = job("package darwin-arm64")
        self.assertEqual(self.run_main([missing, job("package windows-amd64", "failure", 3, ["x"])], ["success"])[1], "")
        self.assertEqual(self.run_main([missing], ["failure"])[1], "")
        self.assertEqual(self.run_main([missing], [None])[1], "")

    def test_the_gate_reads_an_output_for_every_job_and_falls_back_to_our_own_result(self):
        steps = yaml.safe_load(TEST_YML)["jobs"]["ci"]["steps"]
        env = next(s for s in steps if "ci_gate.py" in s.get("run", ""))["env"]
        for name, job_id in (("PLATFORM", "platform"), ("S4U", "s4u"), ("MACOS_ROOT", "macos-root"), ("PACKAGE", "package")):
            self.assertEqual(env[name], f"${{{{ steps.second.outputs.{job_id} || needs.{job_id}.result }}}}")


class Inherited(unittest.TestCase):
    def test_a_run_left_cancelled_by_a_job_that_passed_elsewhere_is_judged_by_its_ci_job(self):
        def fetch(ci):
            return lambda path: json.dumps({"jobs": [{"name": "CI", "conclusion": ci}]} if "/jobs" in path else {"workflow_runs": [{"id": 1, "status": "completed", "conclusion": "cancelled"}]})
        self.assertEqual(ci_gate.run_verdict("o/r", SHA, fetch("success"))[:2], (True, True))
        self.assertEqual(ci_gate.run_verdict("o/r", SHA, fetch("cancelled"))[:2], (True, False))


if __name__ == "__main__":
    unittest.main()
