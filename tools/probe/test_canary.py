#!/usr/bin/env python3
"""Tests for canary.py: result parsing, bounded history, and alert-once / recover-once per step."""
import json, multiprocessing, os, sys, tempfile, unittest
from types import SimpleNamespace
from unittest.mock import patch
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import canary  # noqa: E402

OK = '{"step":"exec_a_to_b","ok":true,"seconds":1}'
BAD = '{"step":"exec_a_to_b","ok":false,"seconds":45,"error":"machine unreachable"}'


def run(lines, rc, started="2026-11-11T10:00:00Z"):
    steps = canary.parse("\n".join(lines), rc)
    return {"started": started, "finished": started, "seconds": 1, "ok": all(s["ok"] for s in steps), "steps": steps}


class Parse(unittest.TestCase):
    def test_steps_and_noise(self):
        steps = canary.parse("ssh: warning\n" + OK + "\n" + BAD + "\n[1, 2]\n", 1)
        self.assertEqual([(s["step"], s["ok"]) for s in steps], [("exec_a_to_b", True), ("exec_a_to_b", False)])
        self.assertEqual(steps[1]["error"], "machine unreachable")

    def test_no_output_is_a_failure(self):
        self.assertEqual(canary.parse("", 124), [{"step": "probe", "ok": False, "seconds": 0,
                                                    "error": "probe printed no result (exit 124)"}])

    def test_nonzero_exit_with_only_passes_is_a_failure(self):
        self.assertFalse(run([OK], 2)["ok"])
        timed_out = canary.parse(BAD, 124)
        self.assertEqual([step["step"] for step in timed_out], ["exec_a_to_b", "probe"])

    def test_wrong_types_are_ignored(self):
        self.assertEqual(canary.parse('{"step":"x","ok":"true"}', 0)[0]["step"], "probe")


class BrowserSteps(unittest.TestCase):
    """The status page's Previews unit is fed by the browser run's browser_status_preview step (the node config's `steps` maps it)."""
    def state(self, started, steps):
        d = tempfile.mkdtemp()
        Path(d, "status.json").write_text(json.dumps({"browser_last": {"started": started, "steps": steps}}))
        return Path(d)

    def test_fresh_run_steps_are_returned_and_old_or_missing_ones_are_not(self):
        steps = [{"step": "browser_status_preview", "ok": True, "seconds": 0}, {"step": "x", "ok": "no"}]
        at = canary.datetime(2026, 12, 2, 15, 0, 0, tzinfo=canary.timezone.utc).timestamp()
        with patch.object(canary, "STATE", self.state("2026-12-02T15:00:00Z", steps)):
            self.assertEqual([s["step"] for s in canary.fresh_browser_steps(at + 60)], ["browser_status_preview"])
            self.assertEqual(canary.fresh_browser_steps(at + canary.BROWSER_STALE + 1), [])
        with patch.object(canary, "STATE", Path(tempfile.mkdtemp())):
            self.assertEqual(canary.fresh_browser_steps(at), [])
        with patch.object(canary, "STATE", Path(tempfile.mkdtemp())), patch.dict(os.environ, {"BROWSER_CANARY_STATE": str(self.state("2026-12-02T15:00:00Z", steps))}):
            self.assertEqual([s["step"] for s in canary.fresh_browser_steps(at + 60)], ["browser_status_preview"])  # a browser canary in its own container

    def test_a_browser_step_that_failed_in_one_run_only_is_posted_as_recovered_until_a_second_run_fails_it(self):
        at = canary.datetime(2026, 12, 2, 15, 0, 0, tzinfo=canary.timezone.utc).timestamp()
        steps = [{"step": "browser_status_preview", "ok": False, "seconds": 0, "error": "not Live"}]
        for failures, recovered in ((1, True), (2, None)):
            d = Path(tempfile.mkdtemp())
            Path(d, "status.json").write_text(json.dumps({"browser_last": {"started": "2026-12-02T15:00:00Z", "steps": steps}, "consecutive_failures": {"browser_status_preview": failures}}))
            with patch.object(canary, "STATE", d):
                [step] = canary.fresh_browser_steps(at + 60)
            self.assertEqual((step["ok"], step.get("recovered")), (False, recovered))

    def test_the_mapped_browser_step_becomes_a_previews_result(self):
        import status_report as sr
        out = sr.step_results([{"step": "browser_status_preview", "ok": False, "seconds": 0, "error": "not Live"}], {"browser_status_preview": "previews"})
        self.assertEqual(out, [{"unit": "previews", "ok": False, "ms": 0, "error": "not Live"}])


class StatusPage(unittest.TestCase):
    """The public status page's own freshness: a dead cron leaves the last green results up, so the device alerts on a stale `at`."""
    CFG = {"url": "https://status.example.test/api/probe"}

    def page(self, body=None, error=None):
        asked = []

        class Answer:
            def __enter__(self): return self
            def __exit__(self, *exc): return False
            def read(self, n): return json.dumps(body).encode()

        def urlopen(request, timeout):
            asked.append(request.full_url)
            if error:
                raise error
            return Answer()
        with patch("status_report.load_config", return_value=self.CFG):
            return canary.status_page_step(urlopen), asked

    def test_a_large_page_body_is_read_whole(self):
        now = 1_800_000_000_000
        big = {"now": now, "at": now - 1000, "public": {"days": ["x" * 60] * 5000}}  # well over 64 KB
        self.assertGreater(len(json.dumps(big)), 300_000)
        self.assertTrue(self.page(big)[0]["ok"])
        self.assertIn("no decision yet", self.page({"now": now, "at": 0})[0]["error"])  # the Worker reports 0 before its first decision
        self.assertIn("could not be read", self.page(error=ValueError("bad url"))[0]["error"])

    def test_a_fresh_page_passes_and_a_stale_one_fails(self):
        now = 1_800_000_000_000
        ok, asked = self.page({"now": now, "at": now - 61_000, "delayed": False})
        self.assertTrue(ok["ok"]); self.assertEqual(asked, ["https://status.example.test/api/page"])
        self.assertTrue(self.page({"now": now, "at": now - 300_000})[0]["ok"])
        stale, _ = self.page({"now": now, "at": now - 301_000, "delayed": True})
        self.assertFalse(stale["ok"]); self.assertIn("301 s old", stale["error"])

    def test_an_unreadable_page_or_one_without_a_decision_fails(self):
        self.assertIn("could not be read", self.page(error=OSError("timed out"))[0]["error"])
        self.assertIn("could not be read", self.page({"now": 1})[0]["error"])  # no `at`
        self.assertIn("no decision yet", self.page({"now": 1, "at": None, "delayed": True})[0]["error"])
        self.assertIn("no decision yet", self.page({"now": "x", "at": 1})[0]["error"])

    def test_the_check_after_an_access_run_records_a_statuspage_run_and_never_raises(self):
        recorded = []
        step = {"step": "statuspage", "ok": False, "seconds": 1, "error": "stale"}
        with patch.object(canary, "status_page_step", return_value=step), patch.object(canary, "record", side_effect=lambda run, alert: recorded.append((run["group"], run["ok"], run["steps"]))):
            canary.check_status_page(print)
        self.assertEqual(recorded, [("statuspage", False, [step])])
        recorded.clear()
        with patch.object(canary, "status_page_step", return_value=None), patch.object(canary, "record", side_effect=lambda *a: recorded.append(a)):
            canary.check_status_page(print)  # no Worker configured
        with patch.object(canary, "status_page_step", side_effect=RuntimeError("boom")), patch.object(canary, "record", side_effect=lambda *a: recorded.append(a)):
            canary.check_status_page(print)
        self.assertEqual(recorded, [])

    def test_no_worker_in_the_config_checks_nothing(self):
        with patch("status_report.load_config", return_value=None):
            self.assertIsNone(canary.status_page_step())

    def test_two_stale_runs_in_a_row_alert_once_and_never_make_the_canary_red(self):
        stale = {"step": "statuspage", "ok": False, "seconds": 1, "error": "the status page's newest decision is 400 s old: its cron has stopped"}
        fresh = {"step": "statuspage", "ok": True, "seconds": 1}
        run = lambda step, at: {"started": at, "finished": at, "seconds": 1, "ok": step["ok"], "steps": [step], "group": "statuspage"}
        status, lines = canary.advance({}, run(stale, "2026-12-15T10:00:00Z"))
        self.assertEqual(lines, [])
        status, lines = canary.advance(status, run(stale, "2026-12-15T10:02:00Z"))
        self.assertEqual(len(lines), 1); self.assertIn("canary RED: statuspage failed 2 runs in a row", lines[0])
        self.assertTrue(status["statuspage_red"]); self.assertFalse(status["red"])  # the deploy gate reads "red"
        self.assertIsNone(status.get("last")); self.assertIsNone(status.get("updated"))  # and "last": a status page run is not an access run
        self.assertTrue(canary.health_payload({**status, "last": None})["red"])  # the admin panel still shows it
        status, lines = canary.advance(status, run(stale, "2026-12-15T10:04:00Z"))
        self.assertEqual(lines, [])
        status, lines = canary.advance(status, run(fresh, "2026-12-15T10:06:00Z"))
        self.assertEqual(lines, ["canary RECOVERED: statuspage passes again (2026-12-15T10:06:00Z)"])
        self.assertFalse(status["statuspage_red"])


class Account(unittest.TestCase):
    def test_account_step_alerts_on_its_first_failure_others_on_the_second(self):
        step_run = lambda step, ok: {"started": "t", "finished": "t", "ok": ok, "steps": [{"step": step, "ok": ok}]}
        _, first = canary.advance({}, step_run("pair", False))
        self.assertEqual(len(first), 1)
        _, none = canary.advance({}, step_run("exec_a_to_b", False))
        self.assertEqual(none, [])

    def test_partial_timeout_belongs_to_the_account_unit(self):
        result = SimpleNamespace(stdout='{"step":"signin","ok":false}', returncode=124)
        with patch.object(canary.subprocess, 'run', return_value=result):
            self.assertEqual([step['step'] for step in canary.account_steps()], ['signin','account'])


class Reminders(unittest.TestCase):
    def feed(self, status, error, at):
        step = {"step": "console_reads", "ok": error is None, **({"error": error} if error else {})}
        return canary.advance(status, {"started": at, "finished": at, "ok": error is None, "steps": [step]})

    def test_changed_error_alerts_again_and_a_stable_one_only_reminds_every_six_hours(self):
        status = {}
        status, lines = self.feed(status, "pb: not found", "2026-12-11T06:30:00Z")
        self.assertEqual(lines, [])
        status, lines = self.feed(status, "pb: not found", "2026-12-11T06:31:00Z")
        self.assertTrue(lines[0].startswith("canary RED: console_reads failed 2 runs"))
        status, lines = self.feed(status, "this machine has no sign-in profile", "2026-12-11T06:32:00Z")
        self.assertEqual(len(lines), 1)
        self.assertIn("now fails differently, since 2026-12-11T06:31:00Z", lines[0])
        self.assertIn("no sign-in profile", lines[0])
        status, lines = self.feed(status, "this machine has no sign-in profile", "2026-12-11T12:31:59Z")
        self.assertEqual(lines, [])
        status, lines = self.feed(status, "this machine has no sign-in profile", "2026-12-11T12:32:00Z")
        self.assertEqual(len(lines), 1)
        self.assertTrue(lines[0].startswith("canary STILL RED: console_reads since 2026-12-11T06:31:00Z"))
        status, lines = self.feed(status, "this machine has no sign-in profile", "2026-12-11T18:32:00Z")
        self.assertEqual(len(lines), 1)  # the reminder clock restarts at each reminder
        status, lines = self.feed(status, None, "2026-12-11T18:33:00Z")
        self.assertEqual(lines, ["canary RECOVERED: console_reads passes again (2026-12-11T18:33:00Z)"])
        self.assertEqual(status["alert_detail"], {})

    def test_references_and_durations_do_not_count_as_a_changed_error(self):
        ref = "support_11111111-2222-4333-8444-555555555555"
        other = "support_aaaaaaaa-2222-4333-8444-555555555555"
        status, _ = self.feed({}, f"GET /v1/me: timed out after 5 s ref={ref}", "2026-12-11T06:30:00Z")
        status, _ = self.feed(status, f"GET /v1/me: timed out after 5 s ref={ref}", "2026-12-11T06:31:00Z")
        status, lines = self.feed(status, f"GET /v1/me: timed out after 5.1 s ref={other}", "2026-12-11T06:32:00Z")
        self.assertEqual(lines, [])
        _, lines = self.feed(status, f"GET /v1/me: HTTP 502 ref={other}", "2026-12-11T06:33:00Z")
        self.assertIn("now fails differently", lines[0])

    def test_a_step_alerted_before_alert_detail_existed_starts_its_clock_without_a_line(self):
        status = {"alerted": ["console_reads"], "consecutive_failures": {"console_reads": 9}}
        status, lines = self.feed(status, "no sign-in profile", "2026-12-11T06:32:00Z")
        self.assertEqual(lines, [])
        self.assertEqual(status["alert_detail"]["console_reads"]["since"], "2026-12-11T06:32:00Z")


class Health(unittest.TestCase):
    def test_payload_keeps_open_failures_and_trims_history_and_errors(self):
        status = {"red": True, "red_since": "t0", "consecutive_failures": {"x": 2}, "alerted": ["x"],
                  "last": {"started": "t1", "finished": "t2", "ok": False, "seconds": 3,
                           "steps": [{"step": "x", "ok": False, "seconds": 1, "error": "e" * 500}]}}
        payload = canary.health_payload(status)
        self.assertEqual(payload["failing"], {"x": 2})
        self.assertEqual(len(payload["last"]["steps"][0]["error"]), 200)
        self.assertIsNone(payload["account_last"])

    def test_push_goes_through_the_operator_reporter(self):
        sys.path.insert(0, str(Path(canary.__file__).resolve().parents[2] / "deploy"))
        import health_report
        with patch.object(health_report, "push") as push:
            canary.push_health("hosts", {"a": 1})
        push.assert_called_once_with("hosts", {"a": 1})


class Record(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        canary.STATE = Path(self.dir.name)
        self.sent = []

    def tearDown(self):
        self.dir.cleanup()

    def record(self, lines, rc, started="2026-11-11T10:00:00Z"):
        return canary.record(run(lines, rc, started), self.sent.append)

    def test_alert_after_two_failures_once_then_recovery_once(self):
        self.record([OK], 0)
        status = self.record([BAD], 1, "2026-11-11T10:01:00Z")
        self.assertEqual(self.sent, [])
        self.assertTrue(status["red"])
        self.assertEqual(status["red_since"], "2026-11-11T10:01:00Z")
        status = self.record([BAD], 1, "2026-11-11T10:02:00Z")
        self.assertEqual(len(self.sent), 1)
        self.assertIn("canary RED: exec_a_to_b failed 2 runs in a row", self.sent[0])
        self.assertEqual(status["red_since"], "2026-11-11T10:01:00Z")
        self.record([BAD], 1)
        self.assertEqual(len(self.sent), 1)
        status = self.record([OK], 0)
        self.assertFalse(status["red"])
        self.assertIsNone(status["red_since"])
        self.assertEqual(len(self.sent), 2)
        self.assertIn("RECOVERED", self.sent[1])
        self.assertEqual((canary.STATE / "alerts.log").read_text().count("\n"), 2)

    def test_preview_steps_alert_on_one_failure_with_the_trace_and_keep_the_evidence(self):
        evidence = {"utc": "2026-11-30T10:00:00.000Z", "edge": "10.0.0.1", "node": "india-mumbai-1", "result": "404", "reference": "support_x",
                    "headers": ["HTTP/2 404"], "body": "Page not found"}
        self.assertEqual(canary.alert_after("ws_10.0.0.1"), 1)
        for name in ("preview", "edge_10.0.0.1"):
            with self.subTest(step=name):
                canary.STATE = Path(self.dir.name) / name
                self.sent.clear()
                bad = json.dumps({"step": name, "ok": False, "error": "first_attempt=404, ok after 2.1 s",
                                  "recovered": True, "evidence": [evidence]})
                status = self.record([bad], 1)
                self.assertEqual(len(self.sent), 1)
                self.assertIn(f"canary RED: {name} failed 1 run (", self.sent[0])
                self.assertIn("[result=404 edge=10.0.0.1 node=india-mumbai-1 at=2026-11-30T10:00:00.000Z ref=support_x]", self.sent[0])
                self.assertTrue(status["red"])
                self.assertFalse(status["last"]["ok"])  # the deploy gate does not count a recovered visit as green
                self.record([OK], 0)
                self.assertFalse(self.record([OK], 0)["red"])
                saved = [json.loads(l) for l in (canary.STATE / "failures.jsonl").read_text().splitlines()]
                self.assertEqual([s["evidence"] for s in saved], [[evidence]])
                self.assertEqual((canary.STATE / "failures.jsonl").stat().st_mode & 0o077, 0)

    def test_other_steps_still_need_two_failures(self):
        for name in ("tunnel", "edges", "ssh_a_to_b", "origin", "probe"):
            self.assertEqual(canary.alert_after(name), 2, name)

    def test_failure_record_is_bounded(self):
        with patch.object(canary, "FAILURES_MAX", 3):
            for minute in range(5):
                self.record([BAD], 1, f"2026-11-11T10:0{minute}:00Z")
        lines = (canary.STATE / "failures.jsonl").read_text().splitlines()
        self.assertEqual([json.loads(l)["run"][-5:] for l in lines], ["2:00Z", "3:00Z", "4:00Z"])

    def test_steps_failing_together_send_one_message(self):
        tunnel_bad = '{"step":"tunnel","ok":false,"seconds":1,"error":"404"}'
        self.record([BAD, tunnel_bad], 1)
        self.record([BAD, tunnel_bad], 1)
        self.assertEqual(len(self.sent), 1)
        self.assertEqual(self.sent[0].count("canary RED"), 2)

    def test_a_single_failure_between_passes_never_alerts(self):
        for lines in ([BAD], [OK], [BAD], [OK]):
            self.record(lines, 0 if lines == [OK] else 1)
        self.assertEqual(self.sent, [])

    def test_other_probe_cannot_clear_a_failure_or_replace_deploy_evidence(self):
        for broken, healthy in [('exec_a_to_b', 'signin'), ('signin', 'exec_a_to_b')]:
            with self.subTest(broken=broken):
                canary.STATE = Path(self.dir.name) / broken
                fail = run([json.dumps({'step': broken, 'ok': False})], 1)
                good = run([json.dumps({'step': healthy, 'ok': True})], 0)
                fail['group'] = 'account' if broken == 'signin' else 'access'
                good['group'] = 'account' if healthy == 'signin' else 'access'
                canary.record(fail, self.sent.append)
                status = canary.record(good, self.sent.append)
                self.assertTrue(status['red'])
                self.assertIn(broken, status['consecutive_failures'])
                access = fail if broken == 'exec_a_to_b' else good
                self.assertEqual(status['last'], access)
                self.assertEqual(len((canary.STATE / 'history.jsonl').read_text().splitlines()), 1)
                self.assertEqual(len((canary.STATE / 'account-history.jsonl').read_text().splitlines()), 1)

    def test_retired_step_counter_is_dropped_and_red_clears(self):
        edge = '{"step":"edge_140.245.11.41","ok":false,"seconds":1,"error":"gone"}'
        for _ in range(51):
            self.record([OK, edge], 1)
        self.assertEqual(self.record([OK, edge], 1)["consecutive_failures"]["edge_140.245.11.41"], 52)
        status = self.record([OK], 0)  # the edge is retired: the run no longer probes it
        self.assertEqual(status["consecutive_failures"], {})
        self.assertEqual(status["alerted"], [])
        self.assertFalse(status["red"])
        self.assertIsNone(status["red_since"])

    def test_retired_step_drop_leaves_the_other_unit_failures(self):
        signin = run(['{"step":"signin","ok":false}'], 1)
        signin["group"] = "account"
        canary.record(signin, self.sent.append)
        status = canary.record(run([OK], 0), self.sent.append)
        self.assertTrue(status["red"])
        self.assertIn("signin", status["consecutive_failures"])

    def test_only_the_matching_unit_can_recover_its_runner_failure(self):
        for group, runner, own_step, other_step in [('access','probe','exec_a_to_b','signin'),
                                                     ('account','account','signin','exec_a_to_b')]:
            with self.subTest(group=group):
                canary.STATE = Path(self.dir.name) / group
                bad = run([json.dumps({'step':runner,'ok':False})],1)
                bad['group'] = group
                canary.record(bad,self.sent.append)
                other = run([json.dumps({'step':other_step,'ok':True})],0)
                other['group'] = 'account' if group == 'access' else 'access'
                self.assertTrue(canary.record(other,self.sent.append)['red'])
                good = run([json.dumps({'step':own_step,'ok':True})],0)
                good['group'] = group
                self.assertFalse(canary.record(good,self.sent.append)['red'])

    def test_parallel_units_keep_both_histories_and_failure_counts(self):
        context = multiprocessing.get_context('fork')
        ready = context.Event()
        def writer(group, step):
            ready.wait(5)
            for i in range(20):
                item = run([json.dumps({'step': step, 'ok': False})], 1)
                item['group'] = group
                canary.record(item, lambda message: None)
        processes = [context.Process(target=writer, args=args) for args in
                     [('access', 'exec_a_to_b'), ('account', 'signin')]]
        try:
            for p in processes:
                p.start()
            ready.set()
            for p in processes:
                p.join(10)
                self.assertEqual(p.exitcode, 0)
            for name in ['history.jsonl', 'account-history.jsonl']:
                self.assertEqual(len((canary.STATE / name).read_text().splitlines()), 20)
            status = json.loads((canary.STATE / 'status.json').read_text())
            self.assertEqual(status['consecutive_failures'], {'exec_a_to_b': 20, 'signin': 20})
            self.assertTrue(status['red'])
        finally:
            for p in processes:
                if p.is_alive():
                    p.terminate()
                    p.join(5)

    def test_history_is_bounded(self):
        canary.HISTORY_MAX = 3
        try:
            for minute in range(5):
                self.record([OK], 0, f"2026-11-11T10:0{minute}:00Z")
        finally:
            canary.HISTORY_MAX = 1440
        lines = (canary.STATE / "history.jsonl").read_text().splitlines()
        self.assertEqual([json.loads(l)["started"] for l in lines],
                         ["2026-11-11T10:02:00Z", "2026-11-11T10:03:00Z", "2026-11-11T10:04:00Z"])


class HealthPush(unittest.TestCase):
    """The admin panel push: three failed runs in a row alert once (health_push_red, never red), one success recovers."""

    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        canary.STATE = Path(self.dir.name)
        self.sent = []

    def tearDown(self):
        self.dir.cleanup()

    def record(self, error, started="2026-11-11T10:00:00Z"):
        with patch.object(canary, "push_health", return_value=error):
            return canary.record(run([OK], 0, started), self.sent.append)

    def test_three_failed_pushes_alert_once_and_stay_off_the_deploy_gate(self):
        self.record("HTTP 503")
        self.record("HTTP 503")
        self.assertEqual(self.sent, [])
        status = self.record("HTTP 503")
        self.assertEqual(self.sent, ["canary can't post its report to the admin panel: HTTP 503"])
        self.assertTrue(status["health_push_red"])
        self.assertFalse(status["red"])
        self.assertFalse(status.get("browser_red", False))
        self.record("HTTP 503")
        self.assertEqual(len(self.sent), 1)
        self.assertEqual(canary.health_payload(status)["red"], False)

    def test_first_success_clears_the_flag_with_one_recovery_line(self):
        for _ in range(3):
            self.record("refused")
        status = self.record(None)
        self.assertFalse(status["health_push_red"])
        self.assertEqual(status["health_push_failures"], 0)
        self.assertEqual(len(self.sent), 2)
        self.assertIn("RECOVERED", self.sent[1])
        self.record(None)
        self.assertEqual(len(self.sent), 2)

    def test_two_failures_then_success_never_alert(self):
        self.record("refused")
        self.record("refused")
        status = self.record(None)
        self.assertEqual(self.sent, [])
        self.assertFalse(status.get("health_push_red", False))

    def test_unconfigured_push_never_alerts(self):
        with patch.dict(os.environ, {}, clear=False):
            os.environ.pop("PAPERBOAT_HEALTH_REPORT_URL", None)
            os.environ.pop("PAPERBOAT_HEALTH_REPORT_TOKEN_FILE", None)
            for _ in range(4):
                canary.record(run([OK], 0), self.sent.append)
        self.assertEqual(self.sent, [])

    def test_reporter_returns_the_error_text_instead_of_raising(self):
        sys.path.insert(0, str(Path(canary.__file__).resolve().parents[2] / "deploy"))
        import health_report
        env = {"PAPERBOAT_HEALTH_REPORT_URL": "https://example.invalid",
               "PAPERBOAT_HEALTH_REPORT_TOKEN_FILE": str(Path(self.dir.name) / "missing-credentials")}
        with patch.dict(os.environ, env), patch("sys.stderr"):
            error = health_report.push("canary", {})
        self.assertIsInstance(error, str)
        self.assertIn("missing-credentials", error)
        with patch.dict(os.environ, {}, clear=False):
            os.environ.pop("PAPERBOAT_HEALTH_REPORT_URL", None)
            self.assertIsNone(health_report.push("canary", {}))



class AlertMessages(unittest.TestCase):
    def test_an_errors_stack_lines_stay_with_their_alert(self):
        message = "canary RED: browser_session failed 1 run: boom\n    at Object.session (x.mjs:62)\n    at async y {\ncanary RED: other failed 1 run"
        self.assertEqual(canary.alert_messages(message), ["canary RED: browser_session failed 1 run: boom at Object.session (x.mjs:62) at async y {", "canary RED: other failed 1 run"])


class AlertDelivery(unittest.TestCase):
    """Alert lines go to the status Worker (alert_url) through a spool: taken or refused lines leave it, others are sent again."""
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        patcher = patch.object(canary, "STATE", Path(self.tmp.name))
        patcher.start(); self.addCleanup(patcher.stop); self.addCleanup(self.tmp.cleanup)
        self.cfg = {"vantage": "region:eu", "alert_url": "https://status.example.test/api/probe/alert", "key_file": "/nonexistent"}
        import status_report
        self.report = status_report
        self.load = patch.object(status_report, "load_config", lambda: self.cfg)
        self.load.start(); self.addCleanup(self.load.stop)

    def spool(self):
        path = canary.STATE / "alerts.spool"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def test_line_shape(self):
        red = canary.alert_line("canary RED: exec_b_to_a failed 2 runs in a row (last 2026-12-02T11:00:00Z): canary-eu -> canary-us: boom\nsecond line", "2026-12-02T11:01:00Z")
        self.assertEqual((red["kind"], red["step"]), ("red", "exec_b_to_a"))
        self.assertNotIn("\n", red["text"])
        self.assertRegex(red["id"], r"^[0-9a-f]{16}$")
        back = canary.alert_line("canary RECOVERED: edge_5.78.221.54 passes again (x)", "2026-12-02T11:02:00Z")
        self.assertEqual((back["kind"], back["step"]), ("recovered", "edge_5.78.221.54"))
        self.assertEqual(canary.alert_line("canary can't post its report", "t")["step"], "canary")
        self.assertEqual(len(canary.alert_line("canary RED: x " + "y" * 900, "t")["text"]), 300)

    def test_accepted_and_rejected_lines_leave_the_spool(self):
        posted = []
        def post(cfg, lines):
            posted.append([l["id"] for l in lines])
            if len(posted) > 1:
                raise OSError("down")
            return [lines[0]["id"]], [lines[1]["id"]]
        with patch.object(self.report, "post_alerts", post):
            canary.flush_alerts(["canary RED: a failed 1 run (x)", "canary RED: b failed 1 run (x)", "canary RED: c failed 1 run (x)"])
        self.assertEqual([s["step"] for s in self.spool()], ["c"])
        self.assertEqual(len(posted[0]), 3)

    def test_a_refused_post_keeps_the_same_lines_for_the_next_run(self):
        def down(cfg, lines):
            raise OSError("HTTP Error 429")
        with patch.object(self.report, "post_alerts", down):
            canary.flush_alerts(["canary RED: a failed 1 run (x)"])
        first = self.spool()
        self.assertEqual(len(first), 1)
        seen = []
        with patch.object(self.report, "post_alerts", lambda cfg, lines: (seen.append(lines) or ([l["id"] for l in lines], []))):
            canary.flush_alerts()
        self.assertEqual(seen[0], first)
        self.assertEqual(self.spool(), [])

    def test_the_spool_is_bounded_and_unconfigured_does_nothing(self):
        def down(cfg, lines):
            raise OSError("down")
        with patch.object(self.report, "post_alerts", down):
            canary.flush_alerts([f"canary RED: s{i} failed 1 run (x)" for i in range(canary.SPOOL_MAX + 5)])
        self.assertEqual(len(self.spool()), canary.SPOOL_MAX)
        self.cfg = {}
        (canary.STATE / "alerts.spool").unlink()
        canary.flush_alerts(["canary RED: z failed 1 run (x)"])
        self.assertEqual(self.spool(), [])


if __name__ == "__main__":
    unittest.main()
