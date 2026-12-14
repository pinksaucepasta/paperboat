#!/usr/bin/env python3
"""Tests for browser_canary.py (judging, the console status check, what a run reports) and for how canary.py records and
collects browser runs. No docker or browser: those are the live runs."""
import json, os, subprocess, sys, tempfile, threading, time, unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parent))
sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
_state = tempfile.TemporaryDirectory()
os.environ["CANARY_STATE"] = _state.name
import browser_canary as bc  # noqa: E402
import canary  # noqa: E402
import progress  # noqa: E402

EDGE, OTHER = "192.0.2.1", "192.0.2.2"
TUNNEL = "https://tunnel.example.test/"
PREVIEW = {"id": "preview_1", "url": "https://preview.example.test/"}
ENV = {"CANARY_TUNNEL_URL": TUNNEL, "CANARY_EDGES": f"{EDGE} {OTHER}", "BROWSER_CANARY_CONSOLE": "https://console.example.test",
       "BROWSER_CANARY_SECRETS": "/s", "BROWSER_CANARY_RUN": "docker exec -i m", "BROWSER_CANARY_PW": "/pw",
       "BROWSER_CANARY_ENGINES": "chromium webkit"}  # two engines keep the per-engine code covered; the default is one


def seen(final, status=200, link="tunnel.example.test", ip=EDGE, codes=(303,), **extra):
    hops = [{"status": c, "method": "GET", "url": f"https://{link}/"} for c in (*codes, status)]
    return {"final": final, "status": status, "hops": hops, "link_ips": [ip] if ip else [], "url": f"https://{link}/",
            "title": final, "text": "", "ms": 5, **extra}


class Judge(unittest.TestCase):
    def test_expected_ends(self):
        self.assertEqual(bc.judge(seen("content"), "content", EDGE), "")
        self.assertEqual(bc.judge(seen("signin"), "signin", EDGE), "")
        self.assertEqual(bc.judge(seen("signin", ip=None), "signin", EDGE), "")  # WebKit reports no address on redirects

    def test_owner_error_page_is_a_failure(self):
        why = bc.judge(seen("paperboat_error", 404, title="Page not found - Paperboat"), "content", EDGE)
        self.assertIn("expected content, got paperboat_error (HTTP 404)", why)

    def test_a_5xx_on_the_way_fails_even_when_the_end_is_right(self):
        self.assertIn("after HTTP 502", bc.judge(seen("content", codes=(502,)), "content", EDGE))

    def test_content_must_be_200_and_through_the_pinned_edge(self):
        self.assertTrue(bc.judge(seen("content", 401), "content", EDGE))
        self.assertIn(f"not the pinned edge {EDGE}", bc.judge(seen("content", ip=OTHER), "content", EDGE))

    def test_signed_out_stuck_or_missing_is_a_failure(self):
        for final in ("stuck", "unreachable", "not_run", "content"):
            self.assertTrue(bc.judge(seen(final), "signin", EDGE), final)

    def test_server_errors_count_the_link_host_only(self):
        result = seen("paperboat_error", 503, codes=(303,))
        result["hops"].insert(1, {"status": 500, "url": "https://console.example.test/x?…"})
        self.assertEqual(bc.server_errors(result, "tunnel.example.test"), [503])


class Trace(unittest.TestCase):
    def test_the_trace_of_a_failed_or_slow_visit_reaches_the_failure_record(self):
        trace = {"ready": "complete", "unfinished": ["+330ms document https://tunnel.example.test/.paperboat/access/callback no answer unfinished after 39000ms"]}
        step = bc.visit_step(bc.Config(ENV), "tunnel", "owner", EDGE, {"chromium": seen("stuck", trace=trace)}, 40, "2026-12-03T14:30:00Z")
        self.assertEqual(step["scenarios"][0]["trace"], trace)
        fine = bc.visit_step(bc.Config(ENV), "tunnel", "owner", EDGE, {"chromium": seen("content")}, 5, "2026-12-03T14:30:00Z")
        self.assertNotIn("trace", fine["scenarios"][0])


MARK = "canary-1796308201-139648"


class Site(BaseHTTPRequestHandler):
    """link.test (the edge) and console.test (the console) on one port: the owner's sign-in round trip with a callback that answers after `callback_ms`."""
    callback_ms, stop = 0, threading.Event()

    def log_message(self, *args):
        pass

    def reply(self, status, body=b"", **headers):
        self.send_response(status)
        for name, value in headers.items():
            self.send_header(name.replace("_", "-"), value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        host, port = self.headers["Host"].split(":")[0], self.server.server_port
        if host == "console.test":
            form = f'<form id=f method=post action="http://link.test:{port}/.paperboat/access/callback"></form><script>f.submit()</script>'
            return self.reply(200, f"<!doctype html><title>Signing in</title>{form}".encode(), Content_Type="text/html")
        if "edge=1" not in (self.headers.get("Cookie") or ""):
            return self.reply(303, location=f"http://console.test:{port}/.paperboat/access/login?transaction_id=t")
        self.reply(200, MARK.encode(), Content_Type="text/html")

    def do_POST(self):
        self.rfile.read(int(self.headers.get("Content-Length") or 0))
        self.stop.wait(self.callback_ms / 1000)
        try:
            self.reply(303, location="/", Set_Cookie="edge=1; Path=/")
        except OSError:
            pass  # the browser gave up on it


@unittest.skipUnless(os.environ.get("BROWSER_CANARY_TEST_PW"), "set BROWSER_CANARY_TEST_PW to a playwright-core index.mjs (with its Chromium) to run the page tests")
class RealBrowser(unittest.TestCase):
    """browser_canary.mjs against a local site: what a visit does while a navigation is pending or finishing."""

    def setUp(self):
        Site.stop = threading.Event()
        self.server = ThreadingHTTPServer(("127.0.0.1", 0), Site)
        self.server.daemon_threads = True
        self.addCleanup(self.server.server_close)
        threading.Thread(target=self.server.serve_forever, daemon=True).start()
        self.addCleanup(self.server.shutdown)
        self.addCleanup(Site.stop.set)

    def visit(self, timeout_ms):
        port = self.server.server_port
        job = {"action": "visit", "console": f"http://console.test:{port}", "state": "/nonexistent/state.json", "timeoutMs": timeout_ms,
               "hosts": {"link.test": "127.0.0.1", "console.test": "127.0.0.1"},
               "visits": [{"id": "v", "url": f"http://link.test:{port}/", "who": "owner", "engine": "chromium", "marker": bc.MARKER, "expect": ["content"]}]}
        started = time.monotonic()
        done = subprocess.run(["node", str(Path(bc.__file__).with_suffix(".mjs"))], input=json.dumps(job), capture_output=True, text=True, timeout=60,
                              env={**os.environ, "PW_MODULE": os.environ["BROWSER_CANARY_TEST_PW"]})
        return json.loads(done.stdout.strip().splitlines()[-1]), time.monotonic() - started

    def test_a_callback_that_answers_late_still_ends_on_the_content(self):
        Site.callback_ms = 1500
        result, _ = self.visit(15000)
        self.assertEqual((result["final"], result["text"], result["title"]), ("content", MARK, ""))
        self.assertNotIn("trace", result)

    def test_a_callback_that_never_answers_ends_at_the_deadline_with_proof_of_where_it_waited(self):
        Site.callback_ms = 60000
        result, took = self.visit(4000)
        self.assertLess(took, 15)  # the looks cannot hang on the pending navigation: the deadline, one bounded read, the trace
        self.assertEqual(result["final"], "stuck")
        self.assertTrue(any("/.paperboat/access/callback no answer unfinished" in line for line in result["trace"]["unfinished"]), result["trace"])
        self.assertIn("ready", result["trace"])


class Step(unittest.TestCase):
    def test_the_default_is_one_engine(self):
        self.assertEqual(bc.Config({k: v for k, v in ENV.items() if k != "BROWSER_CANARY_ENGINES"}).engines, ["chromium"])

    cfg = bc.Config(ENV)

    def test_one_engine_failing_fails_the_step_with_reference_for_the_alert(self):
        results = {"chromium": seen("content"), "webkit": seen("paperboat_error", 404, reference="support_abc", screenshot="x.png")}
        step = bc.visit_step(self.cfg, "tunnel", "owner", EDGE, results, 9, "2026-11-30T05:00:00Z")
        self.assertEqual(step["step"], f"browser_tunnel_owner_{EDGE}")
        self.assertFalse(step["ok"])
        self.assertTrue(step["error"].startswith("webkit:"))
        self.assertIn(f"result=webkit paperboat_error HTTP 404 edge={EDGE} at=2026-11-30T05:00:00Z ref=support_abc", canary.trace(step))
        self.assertEqual([s.get("screenshot") for s in step["scenarios"]], [None, "x.png"])
        self.assertTrue(step["scenarios"][1]["hops"])

    def test_signed_out_expectation_is_configurable(self):
        results = {e: seen("content") for e in ("chromium", "webkit")}
        self.assertFalse(bc.visit_step(self.cfg, "tunnel", "out", EDGE, results, 1, "t")["ok"])
        open_cfg = bc.Config({**ENV, "BROWSER_CANARY_SIGNED_OUT": "content"})
        self.assertTrue(bc.visit_step(open_cfg, "tunnel", "out", EDGE, results, 1, "t")["ok"])
        with self.assertRaises(ValueError):
            bc.Config({**ENV, "BROWSER_CANARY_SIGNED_OUT": "anything"})


class ConsoleStatus(unittest.TestCase):
    def test_labels_mirror_the_console(self):
        self.assertTrue(bc.preview_live({"state": "ready", "edge_state": "ready"}))
        for p in ({"state": "ready", "edge_state": "degraded"}, {"state": "origin_unavailable"}, {"state": "allocating"}):
            self.assertFalse(bc.preview_live(p), p)
        self.assertTrue(bc.tunnel_live({"desired_state": "active", "summary_code": "ready"}))
        self.assertFalse(bc.tunnel_live({"desired_state": "paused", "summary_code": "ready"}))
        self.assertFalse(bc.tunnel_live({"desired_state": "active", "summary_code": "origin_unreachable"}))

    def test_live_while_visitors_get_5xx_fails(self):
        self.assertFalse(bc.status_step("s", "Live", True, ["HTTP 502"])["ok"])
        self.assertTrue(bc.status_step("s", "Live", False, ["HTTP 502"])["ok"])  # the console says something is wrong
        self.assertTrue(bc.status_step("s", "Live", True, [])["ok"])

    def test_unreadable_console_is_a_failure(self):
        with patch.object(bc, "api", lambda cfg, paths: {p: (401, None) for p in paths}):
            steps = bc.link_status(bc.Config(ENV), TUNNEL, PREVIEW, {})
        self.assertEqual([s["ok"] for s in steps], [False, False])

    def test_a_failed_read_names_its_path_and_support_reference(self):
        ref, header = "support_11111111-2222-4333-8444-555555555555", "support_aaaaaaaa-2222-4333-8444-555555555555"
        out, _ = self.api_with([{"/v1/a": {"status": 500, "body": {"error": {"code": "internal_error", "support_reference": ref}}},
                                 "/v1/b": {"status": 500, "reference": header}}])
        with self.assertRaises(RuntimeError) as body_ref:
            bc.items(out["/v1/a"], "/v1/a?limit=100")
        self.assertIn(f"GET /v1/a: the console API answered 500 ref={ref}", str(body_ref.exception))
        with self.assertRaises(RuntimeError) as header_ref:  # an HTML or empty 500: only the header traces it
            bc.items(out["/v1/b"], "/v1/b")
        self.assertIn(f"GET /v1/b: the console API answered 500 ref={header}", str(header_ref.exception))
        with patch.object(bc, "api", lambda cfg, paths: {p: out["/v1/b"] for p in paths}):
            steps = bc.link_status(bc.Config(ENV), TUNNEL, PREVIEW, {})
        self.assertIn(f"GET /v1/tunnels: the console API answered 500 ref={header}", steps[0]["error"])
        self.assertIn(f"GET /v1/previews/{PREVIEW['id']}: the console API answered for the fresh preview: 500 ref={header}", steps[1]["error"])

    def api_with(self, answers):
        """Each browser job takes the next answer {path: line}; returns (api result, the paths of each job)."""
        jobs = []
        def browser(cfg, job, hosts=None, **_):
            jobs.append(job["paths"])
            answer = answers[len(jobs) - 1]
            return [{"path": p, **answer[p]} for p in job["paths"] if p in answer]
        with patch.object(bc, "browser", browser), patch.object(bc, "API_RETRY_PAUSE", 0):
            return bc.api(bc.Config(ENV), ["/v1/a", "/v1/b"]), jobs

    def test_a_reset_on_the_way_to_the_console_is_asked_once_more(self):
        reset = {"status": 0, "error": "apiRequestContext.get: read ECONNRESET"}
        ok = {"status": 200, "body": {"data": {"items": []}}}
        out, jobs = self.api_with([{"/v1/a": reset, "/v1/b": ok}, {"/v1/a": ok}])
        self.assertEqual(jobs, [["/v1/a", "/v1/b"], ["/v1/a"]])  # only the lost path, once
        self.assertEqual(out, {"/v1/a": (200, {"items": []}), "/v1/b": (200, {"items": []})})

    def test_a_path_lost_twice_fails_with_both_errors(self):
        reset = {"status": 0, "error": "read ECONNRESET"}
        out, jobs = self.api_with([{"/v1/a": reset, "/v1/b": reset}, {"/v1/a": reset, "/v1/b": reset}])
        self.assertEqual(len(jobs), 2)
        self.assertEqual(out["/v1/a"][0], 0)
        self.assertIn("read ECONNRESET (and again on a retry: read ECONNRESET)", out["/v1/a"][1])

    def test_a_browser_that_printed_nothing_is_not_run_again(self):
        out, jobs = self.api_with([{}])  # the container failed or timed out as a whole
        self.assertEqual(len(jobs), 1)
        self.assertEqual([out[p][0] for p in ("/v1/a", "/v1/b")], [0, 0])
        self.assertIn("did not answer", out["/v1/b"][1])
        with self.assertRaises(RuntimeError):
            bc.items(out["/v1/a"], "/v1/a")

    def test_an_http_answer_is_never_retried(self):
        out, jobs = self.api_with([{"/v1/a": {"status": 503, "body": {"error": "x"}}, "/v1/b": {"status": 500, "body": {}}}])
        self.assertEqual(len(jobs), 1)
        self.assertEqual([out["/v1/a"][0], out["/v1/b"][0]], [503, 500])

    def listed(self, after_state, status=502):
        live = {"id": "preview_2", "state": "ready", "edge_state": "ready", "endpoint": "https://old.example.test",
                "owner_machine_id": "m1"}
        other = {**live, "id": "preview_3", "owner_machine_id": "someone-else"}
        def api(cfg, paths):
            if paths[0].startswith("/v1/previews?"):
                return {paths[0]: (200, {"items": [live, other]}),
                        paths[1]: (200, {"items": [{"id": "m1", "alias": "canary-a"}, {"id": "someone-else", "alias": "fx-1"}]})}
            return {paths[0]: (200, {**live, "state": after_state})}
        visited = []
        def browser(cfg, job, hosts=None, **_):
            visited.extend(v["url"] for v in job["visits"])
            self.pins = hosts
            return [{"id": job["visits"][0]["id"], **seen("paperboat_error", status, link="old.example.test")}]
        with patch.object(bc, "api", api), patch.object(bc, "browser", browser):
            return bc.listed_status(bc.Config(ENV), "s", "preview_1"), visited

    def test_listed_live_preview_answering_502_fails_only_while_still_live(self):
        step, visited = self.listed("ready")
        self.assertEqual(visited, ["https://old.example.test"])  # only the canary machines' previews
        self.assertEqual(self.pins, {"old.example.test": EDGE})  # pinned to a listed edge, never left to DNS
        self.assertFalse(step["ok"])
        self.assertIn("HTTP 502", step["error"])
        self.assertTrue(self.listed("stopped")[0]["ok"])  # it was on its way out: no lie
        self.assertTrue(self.listed("ready", status=404)[0]["ok"])


class Run(unittest.TestCase):
    def steps(self, signed_in=True, preview=True, results=None):
        jobs = []
        def browser(cfg, job, hosts=None, **_):
            jobs.append((job, hosts))
            if job["action"] == "session":
                return [{"session": "ok"} if signed_in else {"session": "failed", "error": "gone"}]
            out = []
            for v in job["visits"]:
                final = "content" if v["who"] == "owner" else "signin"
                out.append({"id": v["id"], **seen(final, link=bc.host_of(v["url"]), ip=next(iter(hosts.values())))})
            return out
        def create(cfg, marker):
            if not preview:
                raise RuntimeError("quota")
            return PREVIEW
        stopped = []
        with patch.object(bc, "browser", browser), patch.object(bc, "create_preview", create), \
             patch.object(bc, "stop_preview", lambda cfg, p: stopped.append(p["id"])), \
             patch.object(bc, "link_status", lambda *a: []), patch.object(bc, "listed_status", lambda *a: {"step": "browser_status_listed", "ok": True}):
            steps = bc.run_steps(bc.Config(ENV), "20261130", "2026-11-30T05:00:00Z")
        return {s["step"]: s for s in steps}, jobs, stopped

    def test_every_link_visitor_and_edge_with_hosts_pinned_per_edge(self):
        steps, jobs, stopped = self.steps()
        self.assertTrue(all(s["ok"] for s in steps.values()), steps)
        self.assertEqual(len([n for n in steps if n.startswith(("browser_tunnel_", "browser_preview_o"))]), 8)
        visits = [(job, hosts) for job, hosts in jobs if job["action"] == "visit"]
        self.assertEqual([set(hosts.values()) for _, hosts in visits], [{EDGE}, {OTHER}])
        for job, hosts in visits:
            self.assertEqual(set(hosts), {"tunnel.example.test", "preview.example.test"})
            self.assertEqual(len(job["visits"]), 8)
        self.assertEqual(stopped, ["preview_1"])

    def test_no_preview_still_checks_the_tunnel_and_fails_the_preview_scenarios(self):
        steps, _, stopped = self.steps(preview=False)
        self.assertFalse(steps["browser_preview_create"]["ok"])
        self.assertTrue(steps[f"browser_tunnel_owner_{EDGE}"]["ok"])
        self.assertIn("not run: no preview", steps[f"browser_preview_owner_{EDGE}"]["error"])
        self.assertEqual(stopped, [])

    def test_no_session_still_checks_signed_out_and_never_passes_the_owner(self):
        steps, jobs, _ = self.steps(signed_in=False)
        self.assertTrue(steps[f"browser_tunnel_out_{EDGE}"]["ok"])
        self.assertIn("not run: no console session", steps[f"browser_tunnel_owner_{EDGE}"]["error"])
        self.assertFalse(steps["browser_status_listed"]["ok"])
        self.assertTrue(all(v["who"] == "out" for job, _ in jobs if job["action"] == "visit" for v in job["visits"]))

    def test_a_sign_in_killed_midway_still_counts_against_the_limit(self):
        killed = [{"attempted": True}, {"error": "the browser container did not finish within 180 s"}]
        with tempfile.TemporaryDirectory() as d, patch.object(bc, "STATE", Path(d)), patch.object(bc, "browser", lambda *a, **k: killed):
            self.assertFalse(bc.session_step(bc.Config(ENV))["ok"])
            self.assertFalse(bc.signin_due())

    def test_sign_in_is_rate_limited(self):
        with tempfile.TemporaryDirectory() as d, patch.object(bc, "STATE", Path(d)):
            self.assertTrue(bc.signin_due(10_000))
            (Path(d) / "signin-attempt").write_text("9000")
            self.assertFalse(bc.signin_due(10_000))
            self.assertTrue(bc.signin_due(9000 + bc.SIGNIN_EVERY))


def run(group, steps, started="2026-11-30T05:00:00Z", **extra):
    return {"started": started, "finished": started, "ok": all(s["ok"] for s in steps), "steps": steps, "group": group, **extra}


BAD = {"step": f"browser_tunnel_owner_{EDGE}", "ok": False, "error": "got 404"}


class Recording(unittest.TestCase):
    def test_browser_failure_alerts_at_once_and_never_turns_the_deploy_gate_red(self):
        status, _ = canary.advance({}, run("access", [{"step": "tunnel", "ok": True}]))
        status, lines = canary.advance(status, run("browser", [BAD], "2026-11-30T05:01:00Z"))
        self.assertEqual(len(lines), 1)
        self.assertIn("canary RED: browser_tunnel_owner", lines[0])
        self.assertEqual((status["red"], status["browser_red"]), (False, True))
        self.assertEqual(status["last"]["group"], "access")
        self.assertEqual(status["updated"], "2026-11-30T05:00:00Z")
        self.assertTrue(canary.health_payload(status)["red"])  # the admin panel still shows it

    def test_an_access_run_does_not_retire_a_browser_failure_and_the_reverse(self):
        status, _ = canary.advance({}, run("browser", [BAD]))
        status, lines = canary.advance(status, run("access", [{"step": "tunnel", "ok": True}]))
        self.assertEqual(lines, [])
        self.assertTrue(status["browser_red"])
        status, _ = canary.advance(status, run("access", [{"step": "tunnel", "ok": False}]))
        status, _ = canary.advance(status, run("browser", [{**BAD, "ok": True}]))
        self.assertEqual((status["red"], status["browser_red"]), (True, False))  # the access failure stays, the browser one cleared
        self.assertEqual(status["consecutive_failures"], {"tunnel": 1})

    def test_a_collection_without_a_run_keeps_the_browser_failures(self):
        status, _ = canary.advance({}, run("browser", [BAD]))
        lost = run("browser", [{"step": "browser", "ok": False, "error": "no run"}], collector=True)
        status, first = canary.advance(status, lost)
        status, second = canary.advance(status, lost)
        self.assertEqual(first, [])  # one lost ssh is not an alert
        self.assertEqual(len(second), 1)
        self.assertIn(BAD["step"], status["alerted"])
        self.assertEqual(status["browser_last"]["steps"], [BAD])

    def test_its_history_is_its_own(self):
        with tempfile.TemporaryDirectory() as d, patch.object(canary, "STATE", Path(d)), patch.object(canary, "push_health"):
            canary.record(run("browser", [BAD]), lambda message: None)
            self.assertTrue((Path(d) / "browser-history.jsonl").exists())
            self.assertFalse((Path(d) / "history.jsonl").exists())

    def test_progress_page_shows_a_browser_failure_beside_a_green_access_canary(self):
        status, _ = canary.advance({}, run("access", [{"step": "tunnel", "ok": True}]))
        status, _ = canary.advance(status, run("browser", [BAD]))
        line = progress.canary_line({"status": status, "history": []}, progress.ist("2026-11-30T05:01:00Z"))
        self.assertIn("browser RED", line)
        self.assertIn(BAD["step"], line)
        self.assertIn("canary red", line)


class Collect(unittest.TestCase):
    NOW = 1_795_000_000

    def collect(self, stdout="", code=0, seen=None, age=60, raises=None, **fields):
        started = canary.datetime.fromtimestamp(self.NOW - age, canary.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
        if not stdout and not code:
            stdout = json.dumps({**run("browser", [BAD], started), **fields})
        def ssh(*a, **k):
            if raises:
                raise raises
            return SimpleNamespace(stdout=stdout, stderr="denied", returncode=code)
        with patch.object(canary.subprocess, "run", ssh):
            return canary.collected_browser_run("host", seen, self.NOW), started

    def test_a_new_run_is_taken_once(self):
        got, started = self.collect()
        self.assertEqual(got["steps"], [BAD])
        self.assertIsNone(self.collect(seen=started)[0])

    def test_stale_unreadable_foreign_or_unreachable_is_the_browser_step_failing(self):
        for kwargs in ({"age": canary.BROWSER_STALE + 60}, {"code": 255}, {"stdout": "{half"}, {"group": "access"},
                       {"steps": [{"step": "tunnel", "ok": True}]}, {"raises": canary.subprocess.TimeoutExpired("ssh", 20)}):
            got, _ = self.collect(**kwargs)
            self.assertTrue(got["collector"], kwargs)
            self.assertEqual([(s["step"], s["ok"]) for s in got["steps"]], [("browser", False)], kwargs)

    def test_off_without_the_setting(self):
        with patch.dict(os.environ, {}, clear=False), patch.object(canary.subprocess, "run", side_effect=AssertionError("no ssh")):
            os.environ.pop("BROWSER_CANARY_SSH", None)
            canary.collect_browser(lambda message: None)


class LocalMode(unittest.TestCase):
    def test_local_mode_runs_node_here_with_the_pins_in_the_job(self):
        cfg = bc.Config({**ENV, "BROWSER_CANARY_LOCAL": "1"})
        done = SimpleNamespace(stdout='{"id": "a", "final": "content"}\nnot json\n', stderr="", returncode=0)
        with patch.object(bc.subprocess, "run", return_value=done) as run:
            lines = bc.browser(cfg, {"action": "visit"}, hosts={"link.example.test": EDGE})
        command, kwargs = run.call_args.args[0], run.call_args.kwargs
        self.assertEqual(command[0], "node")
        self.assertNotIn("docker", " ".join(command))
        self.assertEqual(json.loads(kwargs["input"])["hosts"], {"link.example.test": EDGE})
        self.assertEqual(lines, [{"id": "a", "final": "content"}])

    def test_local_mode_failure_is_one_error_line(self):
        cfg = bc.Config({**ENV, "BROWSER_CANARY_LOCAL": "1"})
        done = SimpleNamespace(stdout="", stderr="boom", returncode=3)
        with patch.object(bc.subprocess, "run", return_value=done):
            lines = bc.browser(cfg, {"action": "session"})
        self.assertIn("exited 3: boom", lines[-1]["error"])


if __name__ == "__main__":
    unittest.main()
