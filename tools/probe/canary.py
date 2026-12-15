#!/usr/bin/env python3
"""Production canary runner (R-06): runs probe.sh once, records the result, alerts on a repeated failure.

State lives in CANARY_STATE (default ~/.local/state/paperboat-canary):
  statuspage-history.jsonl  the status page freshness checks (status_page_step)
  history.jsonl  access runs only, newest last, at most HISTORY_MAX runs (24 h at one run a minute)
  account-history.jsonl  independently bounded account runs; they never replace access deploy evidence
  browser-history.jsonl  independently bounded browser runs (browser_canary.py, run on another host)
  status.json    the last run, consecutive failures per step, red/green, and the steps already alerted
  alerts.log     every alert and recovery line, also sent to the coordinator thread (CANARY_ALERT_THREAD)
                 status.json also holds health_push_red: the admin panel report failed in three runs in a row
                 (alerts; never "red", the deploy gate does not read it)
  failures.jsonl every failed step with its evidence (status, headers, body, support reference, edge, UTC time; no
                 credentials), newest last, at most FAILURES_MAX; kept after history.jsonl has moved on
A preview step (preview, edge_<address>, ws_<address>) alerts on its first failure: it judges the first visit of a
fresh preview, or one WebSocket held on it, so a repeat is not needed to believe it. Every other access step alerts
when it fails in two runs in a row (they drive a second host over ssh, or fetch the standing tunnel, which one dropped
connection or an edge switch can fail once).
An alerted step alerts again when its error text changes and sends "STILL RED" every REMIND_EVERY (6 h) while it stays
red; its first pass afterwards sends one recovery line.
The browser canary (browser_canary.py) runs on its own host. With BROWSER_CANARY_SSH set (an ssh target), each access
run collects that host's newest run into this state as group "browser": its steps (browser_*) alert on one failure; no
run for BROWSER_STALE seconds, or an unreadable one for two collections in a row, alerts as step "browser". Browser
failures set "browser_red", never "red": "red" is what the deploy gate (deploy/gated-deploy.py) reads, and a browser
result that is minutes old would refuse, or roll back, the very deploy that fixes it.
The status page's own freshness is checked after every access run (status_page_step): the public page's newest decision (/api/page `at`, the status
Worker's last cron run) older than STATUS_PAGE_STALE, or an unreadable page, is a failed step "statuspage" of group "statuspage". Like the browser it alerts
(two runs in a row) and sets "statuspage_red", never "red": a dead status page must not refuse the deploy that fixes it.
The probe's environment (RUN_A, CANARY_A, ...) comes from the unit's EnvironmentFile.
"""
import fcntl, hashlib, json, os, re, subprocess, sys, time, urllib.parse, urllib.request
from contextlib import contextmanager
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
STATE = Path(os.environ.get("CANARY_STATE", Path.home() / ".local/state/paperboat-canary"))
HISTORY_MAX = 1440
FAILURES_MAX = 2000
ALERT_AFTER = 2
# The account probe (sign-in, pair, device login, cleanup, sign-out) is `canary.py --account`, run by its own timer every hour
# (deploy/paperboat-canary-account.timer): WorkOS rate-limits sign-ins and mails new-device alerts, and a 2-minute run must not delay the
# one-minute probes. It runs once per interval, so its steps alert on the first failure.
ACCOUNT_STEPS = {"signin", "pair", "login", "cleanup", "signout", "account"}
BROWSER_STALE = 1200  # four missed 5-minute runs
STATUS_PAGE_STALE = 300  # seconds: a public page whose newest decision is older has a dead cron
STATUS_PAGE_MAX = 4_000_000  # bytes of /api/page read: it carries 90 days of every component and up to 200 incidents
BROWSER_HISTORY = ".local/state/paperboat-browser-canary/browser-history.jsonl"  # relative to the browser host's home
HISTORIES = {"access": "history.jsonl", "account": "account-history.jsonl", "browser": "browser-history.jsonl",
             "statuspage": "statuspage-history.jsonl"}
RUNNERS = {"access": "probe", "account": "account", "browser": "browser", "statuspage": "statuspage"}


def unit(name):
    """Which unit's step this is: a run only recovers or retires its own unit's steps."""
    if name == "browser" or name.startswith("browser_"):
        return "browser"
    if name == "statuspage":
        return "statuspage"
    return "account" if name in ACCOUNT_STEPS else "access"


def now():
    return datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse(stdout, rc):
    """Steps from the probe's JSON lines. A run that printed no step (the runner itself broke) is one
    failed 'probe' step, so it can never read as green."""
    steps = []
    for line in stdout.splitlines():
        try:
            item = json.loads(line)
        except ValueError:
            continue
        if isinstance(item, dict) and isinstance(item.get("step"), str) and isinstance(item.get("ok"), bool):
            steps.append(item)
    if not steps:
        steps = [{"step": "probe", "ok": False, "seconds": 0, "error": f"probe printed no result (exit {rc})"}]
    elif rc != 0 and (rc != 1 or all(s["ok"] for s in steps)):
        steps.append({"step": "probe", "ok": False, "seconds": 0, "error": f"probe exited {rc} after passing steps"})
    return steps


def alert_after(name):
    return 1 if name in ACCOUNT_STEPS or name == "preview" or name.startswith(("edge_", "ws_", "browser_")) else ALERT_AFTER


def trace(step):
    """What finds a failed request in the logs, short enough for an alert line."""
    first = next(iter(step.get("evidence") or []), None)
    if first:
        node = f" node={first['node']}" if first.get("node") else ""
        return f" [result={first['result']} edge={first['edge']}{node} at={first['utc']} ref={first.get('reference') or 'none'}]"
    refs = step.get("references")
    return f" [at={step.get('utc', '?')} ref={' '.join(refs[:3])}]" if refs else ""


REMIND_EVERY = 6 * 3600  # a step that stays red says so again this often (seconds)


def same_error(a, b):
    """Errors compared without what changes every run: support references and durations."""
    clean = lambda text: re.sub(r"support_[0-9a-f-]{36}|\d+(\.\d+)? ?(ms|s)\b", "", text)
    return clean(a) == clean(b)


def red_line(name, step, started, count, was_alerted, detail):
    """The alert line for a step that is over its threshold in this run, or None. A step alerts when it first goes
    red, again when its error text changes (the alert then said something else), and with STILL RED every
    REMIND_EVERY while it stays red. Records what it said in detail."""
    error = step.get("error", "")[:200]
    known = detail.get(name)
    if not was_alerted:
        detail[name] = {"error": error, "since": started, "last": started}
        times = "1 run" if count == 1 else f"{count} runs in a row"
        return f"canary RED: {name} failed {times} (last {started}): {error}{trace(step)}"
    if known is None:  # alerted before alert_detail existed: start the clock now, say nothing
        detail[name] = {"error": error, "since": started, "last": started}
        return None
    if not same_error(error, known["error"]):
        detail[name] = {**known, "error": error, "last": started}
        return f"canary RED: {name} now fails differently, since {known['since']} (last {started}): {error}{trace(step)}"
    try:
        stamp = lambda text: datetime.strptime(text, "%Y-%m-%dT%H:%M:%SZ")
        due = (stamp(started) - stamp(known["last"])).total_seconds() >= REMIND_EVERY
    except ValueError:
        return None
    if not due:
        return None
    detail[name] = {**known, "last": started}
    return f"canary STILL RED: {name} since {known['since']} (last {started}): {error}{trace(step)}"


def advance(status, run):
    """New status from the previous one and this run, plus the alert lines to send."""
    counts = dict(status.get("consecutive_failures", {}))
    alerted = set(status.get("alerted", []))
    detail = dict(status.get("alert_detail", {}))  # step -> {"error", "since", "last"}: what its alert said, first and latest time
    lines = []
    group = run.get("group", "access")
    runner = RUNNERS[group]
    steps = run["steps"]
    # A completed run recovers its unit's synthetic runner failure. Other units cannot clear it.
    if runner not in {step["step"] for step in steps}:
        steps = [{"step": runner, "ok": True}] + steps
    for s in steps:
        name = s["step"]
        if s["ok"]:
            counts.pop(name, None)
            if name in alerted:
                alerted.discard(name)
                detail.pop(name, None)
                lines.append(f"canary RECOVERED: {name} passes again ({run['started']})")
        else:
            counts[name] = counts.get(name, 0) + 1
            if counts[name] >= alert_after(name):
                line = red_line(name, s, run["started"], counts[name], name in alerted, detail)
                alerted.add(name)
                if line:
                    lines.append(line)
    # A step this unit no longer runs (a retired edge) would otherwise keep its counter and hold red forever. Only this
    # unit's own steps are dropped; the other units' failures stay until that unit passes. A collection that found no
    # browser run says nothing about the browser steps, so it drops none.
    ran = {step["step"] for step in steps}
    mine = (lambda name: False) if run.get("collector") else (lambda name: unit(name) == group)
    for name in [n for n in counts if mine(n) and n not in ran]:
        del counts[name]
    alerted = {n for n in alerted if n in ran or not mine(n)}
    detail = {n: d for n, d in detail.items() if n in alerted}
    red = any(unit(n) not in ("browser", "statuspage") for n in counts)
    browser_red = any(unit(n) == "browser" for n in counts)
    statuspage_red = any(unit(n) == "statuspage" for n in counts)

    def since(key, flag, now_red):
        return status.get(key) if now_red and status.get(flag) else (run["started"] if now_red else None)

    access = group == "access"
    new = {**status, "updated": run["finished"] if access else status.get("updated"),
           "last": run if access else status.get("last"),
           "account_last": run if group == "account" else status.get("account_last"),
           "browser_last": run if group == "browser" and not run.get("collector") else status.get("browser_last"),
           "red": red, "red_since": since("red_since", "red", red),
           "browser_red": browser_red, "browser_red_since": since("browser_red_since", "browser_red", browser_red),
           "statuspage_red": statuspage_red, "statuspage_red_since": since("statuspage_red_since", "statuspage_red", statuspage_red),
           "consecutive_failures": counts, "alerted": sorted(alerted), "alert_detail": detail}
    return new, lines


@contextmanager
def record_lock():
    """Both systemd units update one aggregate state; hold a bounded inter-process lock."""
    with (STATE / "record.lock").open("a") as lock:
        end = time.monotonic() + 15
        while True:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= end:
                    raise TimeoutError("canary state writer stayed locked for 15 seconds")
                time.sleep(0.05)
        try:
            yield
        finally:
            fcntl.flock(lock, fcntl.LOCK_UN)


def record(run, alert):
    STATE.mkdir(parents=True, exist_ok=True)
    with record_lock():
        history = STATE / HISTORIES[run.get("group", "access")]
        lines = history.read_text().splitlines() if history.exists() else []
        lines = (lines + [json.dumps(run)])[-HISTORY_MAX:]
        write(history, "\n".join(lines) + "\n")
        failed = [json.dumps({"run": run["started"], **s}) for s in run["steps"] if not s["ok"]]
        if failed:
            failures = STATE / "failures.jsonl"
            kept = failures.read_text().splitlines() if failures.exists() else []
            write(failures, "\n".join((kept + failed)[-FAILURES_MAX:]) + "\n")
        status_path = STATE / "status.json"
        try:
            status = json.loads(status_path.read_text())
        except (OSError, ValueError):
            status = {}
        status, messages = advance(status, run)
        write(status_path, json.dumps(status, indent=1) + "\n")
        log_alerts(messages)
    health = push_health("canary", health_payload(status))
    status, health_messages = mark_health_push(status, health)
    messages = messages + health_messages
    if messages:  # network delivery cannot hold the state lock or delay the other unit
        alert("\n".join(messages))
    return status


def log_alerts(messages):
    if messages:
        with open(STATE / "alerts.log", "a") as log:
            log.write("".join(m + "\n" for m in messages))


HEALTH_PUSH_ALERT_AFTER = 3


def advance_health(status, error):
    """One admin panel push: error is None on success. Three failed runs in a row set health_push_red and alert once;
    the first success after that clears it with one recovery line. Never touches "red" or "browser_red"."""
    if error is None:
        messages = ["canary RECOVERED: its report reaches the admin panel again"] if status.get("health_push_red") else []
        status["health_push_failures"], status["health_push_red"] = 0, False
        return status, messages
    failures = status.get("health_push_failures", 0) + 1
    status["health_push_failures"] = failures
    if failures >= HEALTH_PUSH_ALERT_AFTER and not status.get("health_push_red"):
        status["health_push_red"] = True
        return status, [f"canary can't post its report to the admin panel: {error[:200]}"]
    return status, []


def mark_health_push(status, error):
    """Record the push outcome in the stored status under the state lock, log its alert. Returns (status, alert lines)."""
    status_path = STATE / "status.json"
    with record_lock():
        try:
            stored = json.loads(status_path.read_text())
        except (OSError, ValueError):
            return status, []
        stored, messages = advance_health(stored, error)
        write(status_path, json.dumps(stored, indent=1) + "\n")
        log_alerts(messages)
    return stored, messages


def write(path, text):  # atomic, so the status page and the deploy gate never read half a file
    tmp = path.with_suffix(".tmp")
    tmp.touch(mode=0o600)
    tmp.write_text(text)
    tmp.replace(path)


SPOOL_MAX = 200
SPOOL_POST = 20  # lines per post (the Worker's limit; its byte limit is 8192)


def alert_line(text, at):
    """One alert line for the status Worker: red or recovered, the step it names, one line of at most 300 characters."""
    text = " ".join(text.split())[:300]
    step = re.match(r"canary (?:RED|RECOVERED): ([\w.:>-]{1,64})", text)
    return {"id": hashlib.sha256(f"{at}\n{text}".encode()).hexdigest()[:16], "kind": "recovered" if "RECOVERED" in text[:20] else "red",
            "step": step.group(1) if step else "canary", "text": text, "at": at}


def flush_alerts(messages=()):
    """Queue this run's alert lines in the spool and post what is queued to the status Worker (alert_url in the status probe config,
    signed with the vantage's key). A line leaves the spool when the Worker accepted or rejected it; any other answer keeps it for
    the next run, at most SPOOL_MAX lines.
    shortcut: the spool is not locked, so the hourly account run and a minute run that overlap could drop a queued line; upgrade when alerts must never be lost."""
    try:
        import status_report as report
        cfg = report.load_config()
        if not cfg or not cfg.get("alert_url"):
            return
        spool = STATE / "alerts.spool"
        try:
            queued = [json.loads(line) for line in spool.read_text().splitlines()]
        except (OSError, ValueError):
            queued = []
        queued = (queued + [alert_line(m, now()) for m in messages])[-SPOOL_MAX:]
        while queued:
            batch = queued[:SPOOL_POST]
            while len(json.dumps(batch)) > 7000 and len(batch) > 1:
                batch = batch[:-1]
            try:
                accepted, rejected = report.post_alerts(cfg, batch)
            except Exception as error:  # down, refused, rate limited or an unreadable answer: send the same lines again next run
                print(f"alert post failed: {error}", file=sys.stderr)
                break
            done = set(accepted) | set(rejected)
            queued = [q for q in queued if q["id"] not in done]
            if not done & {b["id"] for b in batch}:
                break
        write(spool, "".join(json.dumps(q) + "\n" for q in queued))
    except Exception as error:  # the alerts.log line is already written; delivery must never fail the run
        print(f"alert delivery failed: {error}", file=sys.stderr)


def alert_messages(message):
    """The alert lines of one message: a line starting "canary " opens a new alert, any other line (an error's stack) belongs to the one before it."""
    out = []
    for line in message.split("\n"):
        if line.strip() and (line.startswith("canary ") or not out):
            out.append(line)
        elif line.strip():
            out[-1] += " " + line.strip()
    return out


def send_alert(message):
    flush_alerts(alert_messages(message))
    thread = os.environ.get("CANARY_ALERT_THREAD")
    if not thread:
        return
    try:  # the alerts.log line is already written; a failed send must not fail the run
        subprocess.run(["t3", "thread", "send", thread, message], timeout=30, capture_output=True)
    except (OSError, subprocess.TimeoutExpired):
        pass


def push_health(source, payload):
    """Latest state for the admin panel, with the write-only health report token (deploy/health_report.py:
    PAPERBOAT_HEALTH_REPORT_URL and PAPERBOAT_HEALTH_REPORT_TOKEN_FILE, both optional). Best effort: the panel shows
    a report that stopped arriving as stale, so a failed push must not fail the run. Returns None when the report
    arrived (or none is configured), else the error text, which record() alerts on after repeated failures."""
    sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "deploy"))
    import health_report
    return health_report.push(source, payload)


def health_payload(status):
    """The canary state the panel shows: red or green, the open step failures, and each unit's last run without its history."""
    def last(run):
        return run and {"started": run["started"], "finished": run["finished"], "ok": run["ok"],
                        "steps": [{"step": s["step"], "ok": s["ok"], "error": s.get("error", "")[:200]} for s in run["steps"]]}
    return {"red": status["red"] or status.get("browser_red", False) or status.get("statuspage_red", False),
            "red_since": status["red_since"] or status.get("browser_red_since") or status.get("statuspage_red_since"), "failing": status["consecutive_failures"],
            "last": last(status.get("last")), "account_last": last(status.get("account_last")), "stale_after_seconds": 300}


def account_steps():
    try:
        done = subprocess.run([sys.executable, str(HERE / "account.py")], capture_output=True, text=True, timeout=420)
        stdout, rc = done.stdout, done.returncode
    except subprocess.TimeoutExpired as error:
        out = error.stdout or ""
        stdout, rc = out.decode(errors="replace") if isinstance(out, bytes) else out, 124
    steps = parse(stdout, rc)
    for step in steps:  # timeout/runner failures belong to this unit even after partial output
        if step["step"] == "probe":
            step["step"] = "account"
    return steps


def collected_browser_run(target, seen, now_epoch=None):
    """The browser host's newest run, None when this state already has it, or the "browser" step's failure when it
    cannot be read or is too old. `seen` is the start of the last browser run recorded here."""
    def lost(why):
        stamp = now()
        return {"started": stamp, "finished": stamp, "seconds": 0, "ok": False, "group": "browser", "collector": True,
                "steps": [{"step": "browser", "ok": False, "seconds": 0, "error": why}]}
    command = ["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=8", target, f"tail -n 1 {BROWSER_HISTORY}"]
    try:
        done = subprocess.run(command, capture_output=True, text=True, timeout=20)
    except (OSError, subprocess.TimeoutExpired) as error:
        return lost(f"the browser canary host did not answer: {type(error).__name__}")
    if done.returncode:
        return lost(f"the browser canary history could not be read (exit {done.returncode}): {done.stderr.strip()[-150:]}")
    try:
        run = json.loads(done.stdout)
        at = datetime.strptime(run["started"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
        if run["group"] != "browser" or not run["steps"] or not all(
                isinstance(s["step"], str) and unit(s["step"]) == "browser" and isinstance(s["ok"], bool) for s in run["steps"]):
            raise ValueError("not a browser run")
    except (ValueError, KeyError, TypeError, AttributeError):
        return lost("the browser canary history has no readable run")
    age = (now_epoch if now_epoch is not None else time.time()) - at
    if age > BROWSER_STALE:
        return lost(f"no browser canary run since {run['started']}")
    return None if run["started"] == seen else run


def collect_browser(alert):
    target = os.environ.get("BROWSER_CANARY_SSH")
    if not target:
        return
    try:
        try:
            seen = (json.loads((STATE / "status.json").read_text()).get("browser_last") or {}).get("started")
        except (OSError, ValueError):
            seen = None
        run = collected_browser_run(target, seen)
        if run:
            record(run, alert)
    except Exception as error:  # the access run is already recorded; collecting must never fail it
        print(f"browser canary collection failed: {error}", file=sys.stderr)


def fresh_browser_steps(now_epoch=None):
    """The steps of the newest browser run recorded here, [] when it is older than BROWSER_STALE or there is none. The status
    page gets them with every access run, so a unit fed by a browser step (Previews) stays fresh between the 5-minute browser runs.
    One run is posted about five times, and the page counts posts: a step that failed in only one run is posted as recovered (it
    fails the canary and its alert, not the page) until a second run in a row fails it."""
    try:  # BROWSER_CANARY_STATE: the state dir of a browser canary that runs in its own container (read-only mount here)
        state = Path(os.environ.get("BROWSER_CANARY_STATE") or STATE)
        last = json.loads((state / "status.json").read_text()).get("browser_last") or {}
        at = datetime.strptime(last["started"], "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
        steps = last["steps"]
        failures = json.loads((state / "status.json").read_text()).get("consecutive_failures") or {}
    except (OSError, ValueError, KeyError, TypeError):
        return []
    if (now_epoch if now_epoch is not None else time.time()) - at > BROWSER_STALE or not isinstance(steps, list):
        return []
    return [{**s, "recovered": True} if not s["ok"] and failures.get(s["step"], 0) < 2 else s
            for s in steps if isinstance(s, dict) and isinstance(s.get("step"), str) and isinstance(s.get("ok"), bool)]


def status_page_step(urlopen=urllib.request.urlopen):
    """The step "statuspage": the public page's newest decision (/api/page `at`, the status Worker's last cron run) is at most STATUS_PAGE_STALE
    old by the Worker's own clock (`now` in the same answer, so this host's clock does not matter). Failed when the page cannot be read or has
    no decision. None when no status probe config names a Worker (the page is at the origin of its `url`)."""
    import status_report as report
    cfg = report.load_config()
    if not cfg or not cfg.get("url"):
        return None
    start = time.monotonic()
    result = lambda ok, error="": {"step": "statuspage", "ok": ok, "seconds": round(time.monotonic() - start, 1), **({} if ok else {"error": error})}
    try:
        request = urllib.request.Request(urllib.parse.urljoin(cfg["url"], "/api/page"), headers={"user-agent": "paperboat-status-probe/1"})  # Cloudflare refuses the default Python agent
        with urlopen(request, timeout=15) as res:
            page = json.loads(res.read(STATUS_PAGE_MAX))
        at, at_now = page["at"], page["now"]
    except Exception as error:  # any failure to read it is a failed check, never a check that silently stops running
        return result(False, f"the status page could not be read: {type(error).__name__}")
    if isinstance(at, bool) or not isinstance(at, (int, float)) or at <= 0 or isinstance(at_now, bool) or not isinstance(at_now, (int, float)):
        return result(False, "the status page has no decision yet")
    age = (at_now - at) / 1000
    return result(True) if age <= STATUS_PAGE_STALE else result(False, f"the status page's newest decision is {int(age)} s old: its cron has stopped")


def check_status_page(alert):
    try:  # the access run is already recorded; this check must never fail it
        step = status_page_step()
        if step:
            stamp = now()
            record({"started": stamp, "finished": stamp, "seconds": step["seconds"], "ok": step["ok"], "steps": [step], "group": "statuspage"}, alert)
    except Exception as error:
        print(f"status page check failed: {error}", file=sys.stderr)


def main():
    started = now()
    clock = time.monotonic()
    if "--account" in sys.argv[1:]:
        steps = account_steps()
    else:
        try:
            done = subprocess.run([str(HERE / "probe.sh")], capture_output=True, text=True, timeout=330)
            stdout, rc = done.stdout, done.returncode
        except subprocess.TimeoutExpired as error:  # its stdout may be bytes even with text=True
            out = error.stdout or ""
            stdout, rc = out.decode(errors="replace") if isinstance(out, bytes) else out, 124
        steps = parse(stdout, rc)
    run = {"started": started, "finished": now(), "seconds": round(time.monotonic() - clock, 1),
           "ok": all(s["ok"] for s in steps), "steps": steps,
           "group": "account" if "--account" in sys.argv[1:] else "access"}
    record(run, send_alert)
    flush_alerts()  # lines the Worker did not take earlier
    if run["group"] == "access":
        collect_browser(send_alert)
        check_status_page(send_alert)
    print(json.dumps(run))
    return 0 if run["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
