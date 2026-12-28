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
        jobs = yaml.safe_load(TEST_YML)["jobs"]
        steps = jobs["ci"]["steps"]
        env = next(s for s in steps if "ci_gate.py" in s.get("run", ""))["env"]
        for name, job_id in (("PLATFORM", "platform"), ("S4U", "s4u"), ("MACOS_ROOT", "macos-root"), ("PACKAGE", "package")):
            self.assertEqual(env[name], f"${{{{ steps.second.outputs.{job_id} || needs.{job_id}.result }}}}")
        self.assertEqual(env["SECOND"], "${{ needs.second.result }}")
        self.assertEqual(jobs["second"]["permissions"], {"contents": "read", "actions": "read"})
        record_env = next(s for s in steps if "ci_reuse.py record" in s.get("run", ""))["env"]
        self.assertEqual((record_env["SECOND_JOBS"], record_env["RUN_ATTEMPT"]), ("${{ needs.changes.outputs.second }}", "${{ github.run_attempt }}"))


class LoadBalance(Base):
    """Upfront splitting across both accounts by live in_progress + queued macos-* job counts."""

    def load_api(self, primary_runs, second_runs, jobs_by_run=None):
        jobs_by_run = jobs_by_run or {}
        def fetch(path):
            if f"repos/{second.REPO}/actions/runs?" in path:
                st = re.search(r"status=(\w+)", path)[1]
                return json.dumps({"workflow_runs": second_runs.get(st, [])})
            if "repos/o/r/actions/runs?" in path:
                st = re.search(r"status=(\w+)", path)[1]
                return json.dumps({"workflow_runs": primary_runs.get(st, [])})
            match = re.search(r"/actions/runs/(\d+)/jobs", path)
            if match:
                return json.dumps({"jobs": jobs_by_run.get(int(match[1]), [])})
            raise AssertionError(path)
        return fetch

    def test_mac_load_counts_in_progress_and_queued_macos_jobs_and_dedups_runs(self):
        r1 = {"id": 10, "display_title": "Test"}
        r2 = {"id": 11, "display_title": "shared on macos-26"}
        r3 = {"id": 12, "display_title": "Test"}
        fetch = self.load_api(
            {"in_progress": [r1], "queued": [r1, r2], "waiting": [r3]},
            {},
            {
                10: [
                    {"status": "in_progress", "labels": ["macos-26"]},
                    {"status": "queued", "labels": ["macos-26"]},
                    {"status": "completed", "labels": ["macos-26"]},
                    {"status": "in_progress", "labels": ["windows-latest"]},
                ],
                11: [],  # just created, no job rows yet -> counted as 1
                12: [{"status": "waiting", "labels": ["macos-26"]}],
            },
        )
        self.assertEqual(second.mac_load("o/r", fetch), 4)

    def test_split_plan_routes_mac_jobs_to_the_account_with_fewer_active_macs(self):
        plan = ci_reuse.github_plan({"platform-cli": "1" * 64, "platform-shared": "2" * 64, "macos-root": "3" * 64, "package": "4" * 64}, find=lambda g, k: None)
        # primary has 3 active Macs, second has 0 -> first 3 Mac jobs go to second, 4th goes to primary (3==3 -> tie breaks to primary)
        jobs = {100: [{"status": "in_progress", "labels": ["macos-26"]}] * 3}
        fetch = self.load_api({"in_progress": [{"id": 100, "display_title": "Test"}]}, {}, jobs)
        with contextlib.redirect_stderr(io.StringIO()):
            split = second.split_plan(plan, "o/r", SHA, fetch=fetch, text=TEST_YML)
        second_names = [j["name"] for j in json.loads(split["second"])]
        self.assertEqual(second_names, ["shared on macos-26", "cli on macos-26", "cli root on macOS"])
        self.assertEqual(split["run_second"], "true")
        self.assertEqual(split["run_macos_root"], "false")
        self.assertEqual([c["os"] for c in json.loads(split["platform"])["include"] if c["os"].startswith("macos-")], [])
        self.assertEqual([p["target"] for p in json.loads(split["package"])["include"]], list(ci_reuse.PACKAGES))

    def test_split_plan_spreads_a_single_run_across_both_accounts_when_both_idle(self):
        plan = ci_reuse.github_plan({}, dispatch=True, shared=True, find=lambda g, k: None)
        fetch = self.load_api({}, {})
        with contextlib.redirect_stderr(io.StringIO()):
            split = second.split_plan(plan, "o/r", SHA, fetch=fetch, text=TEST_YML)
        self.assertEqual([j["name"] for j in json.loads(split["second"])], ["cli on macos-26"])
        self.assertEqual(split["run_macos_root"], "true")
        self.assertEqual([f"{c['module']} on {c['os']}" for c in json.loads(split["platform"])["include"] if c["os"].startswith("macos-")], ["shared on macos-26"])

    def test_split_plan_keeps_all_macs_on_primary_when_second_is_full(self):
        plan = ci_reuse.github_plan({}, dispatch=True, shared=True, find=lambda g, k: None)
        jobs = {200 + i: [{"status": "in_progress", "labels": ["macos-26"]}] for i in range(5)}
        fetch = self.load_api({}, {"in_progress": [{"id": 200 + i, "display_title": "cli on macos-26"} for i in range(5)]}, jobs)
        with contextlib.redirect_stderr(io.StringIO()):
            split = second.split_plan(plan, "o/r", SHA, fetch=fetch, text=TEST_YML)
        self.assertEqual(json.loads(split["second"]), [])
        self.assertEqual(split["run_second"], "false")
        self.assertEqual(split["run_macos_root"], "true")

    def test_split_plan_keeps_a_job_that_reads_a_secret_on_primary(self):
        plan = ci_reuse.github_plan({}, dispatch=True, shared=True, find=lambda g, k: None)
        secret_yml = TEST_YML.replace("RUN: ${{ inputs.run }}", "RUN: ${{ secrets.TOP_SECRET }}")
        fetch = self.load_api({"in_progress": [{"id": 1, "display_title": "Test"}]}, {}, {1: [{"status": "in_progress", "labels": ["macos-26"]}] * 5})
        with contextlib.redirect_stderr(io.StringIO()):
            split = second.split_plan(plan, "o/r", SHA, fetch=fetch, text=secret_yml)
        self.assertEqual(json.loads(split["second"]), [])
        self.assertEqual(split["run_second"], "false")
        self.assertEqual(split["run_macos_root"], "true")

    def test_split_plan_falls_back_to_primary_when_load_api_fails(self):
        plan = ci_reuse.github_plan({}, dispatch=True, shared=True, find=lambda g, k: None)
        def broken(path):
            raise OSError("rate limited")
        with contextlib.redirect_stderr(io.StringIO()):
            split = second.split_plan(plan, "o/r", SHA, fetch=broken, text=TEST_YML)
        self.assertEqual(split["run_second"], "false")
        self.assertEqual(split["run_macos_root"], "true")

    def test_workflow_applies_non_default_inputs_and_refuses_expressions(self):
        default_wf = second.workflow(TEST_YML, "o/r", SHA, job("cli on macos-26"))
        same_wf = second.workflow(TEST_YML, "o/r", SHA, job("cli on macos-26"), inputs={"packages": "", "run": "", "count": "1", "norace": False, "shared": True})
        self.assertEqual(default_wf, same_wf)
        inputs = {"packages": "./internal/session", "run": "^TestX$", "count": "5", "norace": True, "shared": False}
        built = json.loads(second.workflow(TEST_YML, "o/r", SHA, job("cli on macos-26"), inputs=inputs))
        env = next(s["env"] for s in built["jobs"]["platform"]["steps"] if "env" in s)
        self.assertEqual((env["PACKAGES"], env["RUN"], env["COUNT"], env["RACE"], env["SHARED_STEPS"]), ("./internal/session", "^TestX$", "5", "", "false"))
        with self.assertRaisesRegex(ValueError, "expression"):
            second.workflow(TEST_YML, "o/r", SHA, job("cli on macos-26"), inputs={"run": "${{ secrets.X }}"})

    def test_assigned_mode_pushes_exits_1_on_failure_and_never_retries_on_primary(self):
        assigned = [{"name": "cli on macos-26", "label": "macos-26"}]
        commit_id = self.id_of("cli on macos-26")
        for conclusion, want_code in (("success", 0), ("failure", 1)):
            pushed, clock = [], [0]
            api = Api([], runs={})
            def sleep(seconds):
                clock[0] += seconds
                api.runs[commit_id] = done(commit_id, conclusion)
            with mock.patch.object(second, "push", lambda *r: pushed.append(r)), contextlib.redirect_stderr(io.StringIO()):
                code = second.main(["--repo", "o/r", "--sha", SHA, "--run-id", "5", "--run-attempt", "1", "--jobs", json.dumps(assigned), "--timeout", "120"],
                                   fetch=api, now=lambda: clock[0], sleep=sleep)
            self.assertEqual(code, want_code)
            self.assertEqual(pushed, [(f"{commit_id}:refs/heads/ci/{commit_id}",), (f":refs/heads/ci/{commit_id}",)])

    def test_reuse_record_counts_planned_second_account_job_only_by_commit_id_and_never_overrides_primary_failure(self):
        planned = [{"name": "package darwin-arm64", "label": "macos-26"}]
        commit_id = self.id_of("package darwin-arm64")
        # Account 1 ran the other 4 package targets; darwin-arm64 was routed to account 2 (absent from account 1 jobs)
        primary_jobs = [job(n, "success", 3) for n in ci_reuse.GROUPS["package"][1] if n != "package darwin-arm64"]
        api_ok = Api(primary_jobs, runs={commit_id: done(commit_id)})
        keys = {"package": "1" * 64}
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ci_reuse.record("o/r", SHA, "5", keys, api_ok, lambda *a: "", second_jobs=planned, run_attempt=1), (["package"], []))
            self.assertEqual(ci_reuse.record("o/r", OTHER, "5", keys, api_ok, lambda *a: "", second_jobs=planned, run_attempt=1), ([], []))
        # A real failure on account 1 is never turned green by a passing run on account 2
        primary_failed = [*primary_jobs, job("package darwin-arm64", "failure", 3, ["x"])]
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ci_reuse.record("o/r", SHA, "5", keys, Api(primary_failed, runs={commit_id: done(commit_id)}), lambda *a: "", second_jobs=planned, run_attempt=1), ([], []))
        # A failure on account 2 leaves the group unrecorded
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(ci_reuse.record("o/r", SHA, "5", keys, Api(primary_jobs, runs={commit_id: done(commit_id, "failure")}), lambda *a: "", second_jobs=planned, run_attempt=1), ([], []))


class Inherited(unittest.TestCase):
    def test_a_run_left_cancelled_by_a_job_that_passed_elsewhere_is_judged_by_its_ci_job(self):
        def fetch(ci):
            return lambda path: json.dumps({"jobs": [{"name": "CI", "conclusion": ci}]} if "/jobs" in path else {"workflow_runs": [{"id": 1, "status": "completed", "conclusion": "cancelled"}]})
        self.assertEqual(ci_gate.run_verdict("o/r", SHA, fetch("success"))[:2], (True, True))
        self.assertEqual(ci_gate.run_verdict("o/r", SHA, fetch("cancelled"))[:2], (True, False))


if __name__ == "__main__":
    unittest.main()
