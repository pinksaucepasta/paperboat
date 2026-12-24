#!/usr/bin/env python3
"""Browser canary: the canary tunnel and a fresh temporary tunnel as a person's browser sees them (CHECKLIST F9-08).

The access canary (canary.py) and every scripted row fetch with curl, which never signs in like a browser does on
page loads, so a link that 404s its own owner in a browser stayed green. This opens both links in headless Chromium (one engine: it catches a broken deploy,
the E2E suite covers browser compatibility) through EACH address in CANARY_EDGES (a container per edge whose hosts file pins the link hosts), signed out and signed in
as the owner, and then asks the console API what it says about the links: "Live" while a visitor got a 5xx is a failure.

Runs every 5 minutes on a host with docker, never the build host (deploy/paperboat-browser-canary.{service,timer}).
The run is written in canary.py's format as group "browser" (CANARY_STATE: browser-history.jsonl, status.json,
alerts.log, failures.jsonl); the build host's canary collects it (canary.py, BROWSER_CANARY_SSH) and alerts as it does for
every other step. Steps:
  browser_session                         the owner's console session is usable (a password sign-in only when it is gone,
                                          at most one in SIGNIN_EVERY: sign-ins are rate limited and mail new-device alerts)
  browser_temporary_create                  a fresh temporary tunnel of its own origin was made on the temporary tunnel machine
  browser_<tunnel|temporary tunnel>_<out|owner>_<edge address>   the browser ended where it should through that edge
  browser_status_<tunnel|temporary tunnel|listed>  the console does not call a link Live while its visitors get a 5xx
A failed visit keeps its hop chain, final status, X-Paperboat-Reference and a screenshot (CANARY_STATE/shots).
Expected end: the owner reaches the app (its body is the canary marker). Signed out: BROWSER_CANARY_SIGNED_OUT, default
"signin": a Free plan publication asks a visitor to sign in (edge NavigationGated), so the visit must end on the sign-in
page with no Paperboat error page and no 5xx; "content" for an account whose public links are open to everyone.

env: CANARY_TUNNEL_URL, CANARY_EDGES (space separated), BROWSER_CANARY_CONSOLE (the console links sign visitors in at),
BROWSER_CANARY_SECRETS (directory holding the mode-0600 files email and password; never printed),
BROWSER_CANARY_RUN (command prefix running its trailing arguments as the temporary tunnel machine's pb user, like RUN_B in probe.sh),
BROWSER_CANARY_PW (directory holding node_modules/playwright-core of the image's version), CANARY_STATE,
[BROWSER_CANARY_ENGINES "chromium", BROWSER_CANARY_IMAGE, BROWSER_CANARY_DOCKER "sudo -n docker",
BROWSER_CANARY_LOCAL (1: this process already runs in the browser image, with CANARY_STATE=/state, BROWSER_CANARY_SECRETS=/secret
and PW_MODULE set, so each job is a node child here and no docker is needed: tools/probe/device),
BROWSER_CANARY_MACHINES: alias prefix of the machines whose listed temporary tunnels are checked, default "canary-"].
--no-record: print the run and exit by its result without touching history or status (the full E2E row).
"""
import fcntl, json, os, re, shlex, subprocess, sys, time
from pathlib import Path
from urllib.parse import urlsplit

HERE = Path(__file__).resolve().parent
STATE = Path(os.environ.get("CANARY_STATE", Path.home() / ".local/state/paperboat-browser-canary"))
os.environ.setdefault("CANARY_STATE", str(STATE))
sys.path.insert(0, str(HERE))
import canary

IMAGE = "mcr.microsoft.com/playwright:v1.65.1-noble"
SIGNIN_EVERY = 1800
VISIT_TIMEOUT = 40  # seconds one visit may take to settle
SHOTS_MAX = 60
LISTED_MAX = 5
MARKER = r"canary-\d+(-\d+)?(-b)?"


class Config:
    def __init__(self, env):
        self.tunnel = env["CANARY_TUNNEL_URL"].rstrip("/") + "/"
        self.edges = env["CANARY_EDGES"].split()
        self.console = env["BROWSER_CANARY_CONSOLE"].rstrip("/")
        self.secrets = Path(env["BROWSER_CANARY_SECRETS"])
        self.run = shlex.split(env["BROWSER_CANARY_RUN"])
        self.pw = env["BROWSER_CANARY_PW"]
        self.image = env.get("BROWSER_CANARY_IMAGE", IMAGE)
        self.docker = shlex.split(env.get("BROWSER_CANARY_DOCKER", "sudo -n docker"))
        self.local = env.get("BROWSER_CANARY_LOCAL") == "1"
        self.engines = env.get("BROWSER_CANARY_ENGINES", "chromium").split()
        self.signed_out = env.get("BROWSER_CANARY_SIGNED_OUT", "signin")
        self.machines = env.get("BROWSER_CANARY_MACHINES", "canary-")
        self.pb = env.get("PB", "/usr/local/bin/pb")
        if self.signed_out not in ("signin", "content") or not self.edges:
            raise ValueError("BROWSER_CANARY_SIGNED_OUT is signin or content, and CANARY_EDGES names at least one edge")


def browser(cfg, job, hosts=None, timeout=240):
    """One job for browser_canary.mjs in its own container; `hosts` {name: address} pins names to one edge. The JSON lines
    it printed, plus an {"error": ...} line when the container failed or ran out of time."""
    if cfg.local:
        return local_browser(cfg, job, hosts, timeout)
    name = f"pb-browser-canary-{os.getpid()}-{int(time.monotonic() * 1000)}"
    cmd = [*cfg.docker, "run", "--rm", "-i", "--init", "--ipc=host", "--name", name,
           "--user", f"{os.getuid()}:{os.getgid()}", "-e", "HOME=/tmp", "--cpus", "2", "--memory", "2g"]
    for host, address in (hosts or {}).items():
        cmd += ["--add-host", f"{host}:{address}"]
    cmd += ["-v", f"{HERE}:/code:ro", "-v", f"{cfg.pw}:/pw:ro", "-v", f"{STATE}:/state",
            "-v", f"{cfg.secrets}:/secret:ro", cfg.image, "node", "/code/browser_canary.mjs"]
    job = {"console": cfg.console, "state": "/state/console-state.json", **job}
    error = ""
    try:
        done = subprocess.run(cmd, input=json.dumps(job), capture_output=True, text=True, timeout=timeout)
        out = done.stdout
        if done.returncode:
            error = f"the browser container exited {done.returncode}: {done.stderr.strip()[-200:]}"
    except subprocess.TimeoutExpired as expired:
        out = expired.stdout or ""
        out = out.decode(errors="replace") if isinstance(out, bytes) else out
        error = f"the browser container did not finish within {timeout} s"
        subprocess.run([*cfg.docker, "rm", "-f", name], capture_output=True, timeout=60)
    lines = []
    for line in out.splitlines():
        try:
            lines.append(json.loads(line))
        except ValueError:
            pass
    return lines + ([{"error": error}] if error else [])


def local_browser(cfg, job, hosts, timeout):
    """browser() without a container per job: node runs here and the job carries the pins (browser_canary.mjs launchOptions)."""
    job = {"console": cfg.console, "state": f"{STATE}/console-state.json", **job, "hosts": hosts or {}}
    error = ""
    try:
        done = subprocess.run(["node", str(HERE / "browser_canary.mjs")], input=json.dumps(job), capture_output=True, text=True, timeout=timeout)
        out = done.stdout
        if done.returncode:
            error = f"the browser job exited {done.returncode}: {done.stderr.strip()[-200:]}"
    except subprocess.TimeoutExpired as expired:
        out = expired.stdout or ""
        out = out.decode(errors="replace") if isinstance(out, bytes) else out
        error = f"the browser job did not finish within {timeout} s"
    lines = []
    for line in out.splitlines():
        try:
            lines.append(json.loads(line))
        except ValueError:
            pass
    return lines + ([{"error": error}] if error else [])


# --- the temporary tunnel ---------------------------------------------------------------------------------------------------

def on_machine(cfg, script, timeout=60):
    done = subprocess.run([*cfg.run, "timeout", str(timeout), "sh", "-s"], input=f"cd; {script}\n",
                          capture_output=True, text=True, timeout=timeout + 15)
    if done.returncode:
        raise RuntimeError(f"exit {done.returncode}: {(done.stderr or done.stdout).strip()[-250:]}")
    return done.stdout.strip()


def create_temporary(cfg, marker, life=600):
    """A new temporary tunnel of its own origin (a private directory, a kernel-picked port), as probe.sh makes one."""
    port = on_machine(cfg, f"""d=$(mktemp -d) && mkdir $d/www && echo {marker} >$d/www/index.html || exit 1
(setsid sh -c "timeout {life} python3 -u -m http.server 0 --bind 127.0.0.1 --directory $d/www >$d/log 2>&1; rm -rf $d" >/dev/null 2>&1 &)
for _ in $(seq 50); do p=$(sed -n 's/^Serving HTTP on .* port \\([0-9]*\\) .*/\\1/p' $d/log 2>/dev/null); [ -n "$p" ] && break; sleep 0.1; done
[ -n "$p" ] && echo $p || {{ echo "temporary tunnel origin did not start: $(tail -c 200 $d/log)" >&2; exit 1; }}""")
    if not re.fullmatch(r"\d+", port):
        raise RuntimeError(f"temporary tunnel origin answered {port[:100]!r}, not its port")
    answer = on_machine(cfg, f"{cfg.pb} preview {port} --background --ttl {(life + 59) // 60}m --json", 90)
    try:
        body = json.loads(answer)
        body = body.get("data", body)
        return {"id": body["id"], "url": (body.get("url") or body["stable_endpoint"]).rstrip("/") + "/"}
    except (ValueError, KeyError, TypeError, AttributeError):
        raise RuntimeError(f"unexpected temporary tunnel answer: {answer[:200]}") from None


def stop_temporary(cfg, temporary):
    try:  # a temporary tunnel it cannot stop ends at its TTL; the run's result is already decided
        on_machine(cfg, f"{cfg.pb} tunnel delete {shlex.quote(temporary['id'])} --json")
    except (RuntimeError, OSError, subprocess.TimeoutExpired) as error:
        print(f"temporary tunnel {temporary['id']} was not stopped: {error}", file=sys.stderr)


# --- judging -------------------------------------------------------------------------------------------------------

def expected(cfg, who):
    return "content" if who == "owner" else cfg.signed_out


def host_of(url):
    return urlsplit(url).hostname or ""


def server_errors(result, link_host):
    """The 5xx answers a visitor got from the link's own host."""
    return [hop["status"] for hop in result.get("hops", [])
            if hop.get("status", 0) >= 500 and host_of(hop.get("url", "").replace("?…", "")) == link_host]


def judge(result, want, edge):
    """Why this visit is a failure, or '' when it ended where it should through the edge it was pinned to."""
    final, status = result.get("final"), result.get("status", 0)
    wrong = [ip for ip in result.get("link_ips", []) if edge and ip != edge]
    if wrong:
        return f"the browser reached {', '.join(wrong)}, not the pinned edge {edge}"
    bad = [hop["status"] for hop in result.get("hops", []) if hop.get("status", 0) >= 500]
    if final == want and not bad and (want != "content" or status == 200):
        return ""
    text = " ".join(str(result.get(k, "")) for k in ("title", "text")).strip() or result.get("error", "")
    seen = f"{final} (HTTP {status or 'none'})" if final != want or not bad else f"{final} after HTTP {bad[0]}"
    return f"expected {want}, got {seen} at {result.get('url', '?')}: {text[:140]}"


def chain(result):
    return [f"{hop.get('status') or 'failed: ' + hop.get('failed', '?')} {hop.get('method', 'GET')} {hop.get('url')}"
            + (f" @{hop['ip']}" if hop.get("ip") else "") + (f" ref={hop['reference']}" if hop.get("reference") else "")
            for hop in result.get("hops", [])]


def visit_step(cfg, link, who, edge, results, seconds, utc):
    """One step for one link, one visitor and one edge, over every configured engine (default: chromium only)."""
    want = expected(cfg, who)
    scenarios, errors, evidence = [], [], []
    for engine in cfg.engines:
        result = results.get(engine) or {"final": "not_run", "status": 0, "error": "the browser printed no result"}
        why = judge(result, want, edge)
        scenario = {"engine": engine, "ok": not why, "final": result.get("final"), "status": result.get("status", 0),
                    "reference": result.get("reference", ""), "ms": result.get("ms", 0), "hops": chain(result)}
        if result.get("trace"):  # present for a visit that failed or was slow: where its time went
            scenario["trace"] = result["trace"]
        if why:
            errors.append(f"{engine}: {why}")
            scenario["screenshot"] = result.get("screenshot", "")
            evidence.append({"result": f"{engine} {result.get('final')} HTTP {result.get('status', 0)}", "edge": edge,
                             "utc": utc, "reference": result.get("reference") or None})
        scenarios.append(scenario)
    step = {"step": f"browser_{link}_{who}_{edge}", "ok": not errors, "seconds": seconds, "scenarios": scenarios}
    if errors:
        step["error"] = " | ".join(errors)
        step["evidence"] = evidence
    return step


# --- what the console says ----------------------------------------------------------------------------------------

def temporary_live(temporary):
    """console/components/tunnels/tunnel-status.tsx temporaryState: the label "Live"."""
    lease = temporary.get("lease") or {}
    return lease.get("state") == "ready" and lease.get("edge_state") not in ("down", "degraded")


def tunnel_live(tunnel):
    """console/components/tunnels/tunnel-status.tsx tunnelState: the label "Live"."""
    return tunnel.get("desired_state") != "paused" and tunnel.get("summary_code") == "ready"


API_RETRY_PAUSE = 0.5  # seconds before the one retry of a path that got no HTTP answer


def api_once(cfg, paths):
    """({path: (status, data)}, the paths the browser printed a line for)."""
    out = {path: (0, "the console API did not answer") for path in paths}
    seen = set()
    for line in browser(cfg, {"action": "api", "paths": paths}, timeout=120):
        if line.get("path") in out:
            seen.add(line["path"])
            body = line.get("body")
            status = line.get("status", 0)
            data = body.get("data", body) if isinstance(body, dict) else line.get("error")
            if status >= 400:  # keep what traces the failure: the error body's reference, else the Support-Reference header
                error = body.get("error") if isinstance(body, dict) else None
                reference = (error.get("support_reference") if isinstance(error, dict) else None) or line.get("reference")
                data = {"failed_body": data, "reference": reference if isinstance(reference, str) else ""}
            out[line["path"]] = (status, data)
    return out, seen


def api(cfg, paths):
    """{path: (status, data)}; a path with no answer is (0, error text).
    A path that got no HTTP answer at all (status 0: a reset or refused connection on the way to the console) is asked
    once more in a fresh browser, as the console's own pages retry a failed read (console/components/providers.tsx):
    a single TCP reset between this host and Cloudflare (eu-1 2026-12-09 03:20Z, the request never reached the console)
    is not the console misreporting a link. Any HTTP answer, 5xx included, is the console's and is never retried, and
    neither is a browser that printed nothing for a path (it failed or ran out of time as a whole: a second 120 s
    container would only double a broken run)."""
    out, seen = api_once(cfg, paths)
    lost = [path for path, (status, _) in out.items() if status == 0 and path in seen]
    if lost:
        time.sleep(API_RETRY_PAUSE)
        again, _ = api_once(cfg, lost)
        for path in lost:
            if again[path][0] != 0:
                out[path] = again[path]
            else:
                out[path] = (0, f"{out[path][1]} (and again on a retry: {again[path][1]})")
    return out


def failure(path, answer, what="the console API answered"):
    """One line for a read that failed: the request path, the status, the support reference and the start of the body."""
    status, data = answer
    reference = ""
    if isinstance(data, dict) and "failed_body" in data:
        data, reference = data["failed_body"], data["reference"]
    return f"GET {path.partition('?')[0]}: {what} {status} ref={reference or 'none'}: {str(data)[:150]}"


def items(answer, path):
    status, data = answer
    if status != 200 or not isinstance(data, dict) or not isinstance(data.get("items"), list):
        raise RuntimeError(failure(path, answer))
    return data["items"]


def status_step(name, label, live, failures, seconds=0):
    """The console's label against what the visitors got: `failures` are the 5xx descriptions of that link's visits."""
    if live and failures:
        return {"step": name, "ok": False, "seconds": seconds,
                "error": f'the console shows "{label}" while visitors got a 5xx: {"; ".join(failures)[:300]}'}
    return {"step": name, "ok": True, "seconds": seconds, "console_live": live, "visitor_5xx": len(failures)}


def link_status(cfg, tunnel_url, temporary, bad):
    """Console status steps for the two links of this run; `bad` {link: [5xx descriptions]}."""
    paths = ["/v1/tunnels?limit=100"] + ([f"/v1/tunnels/{temporary['id']}"] if temporary else [])
    answers = api(cfg, paths)
    steps = []
    try:
        match = [t for t in items(answers[paths[0]], paths[0]) if str(t.get("stable_endpoint", "")).rstrip("/") == tunnel_url.rstrip("/")]
        if not match:
            raise RuntimeError("the console does not list the canary tunnel for this account")
        steps.append(status_step("browser_status_tunnel", "Healthy", tunnel_live(match[0]), bad.get("tunnel", [])))
    except RuntimeError as error:
        steps.append({"step": "browser_status_tunnel", "ok": False, "seconds": 0, "error": str(error)})
    if temporary:
        status, data = answers[paths[1]]
        if status == 200 and isinstance(data, dict):
            steps.append(status_step("browser_status_temporary", "Live", temporary_live(data), bad.get("temporary", [])))
        else:
            steps.append({"step": "browser_status_temporary", "ok": False, "seconds": 0,
                          "error": failure(paths[1], answers[paths[1]], "the console API answered for the fresh temporary tunnel:")})
    else:
        steps.append({"step": "browser_status_temporary", "ok": False, "seconds": 0, "error": "not run: no temporary tunnel"})
    return steps


def listed_status(cfg, stamp, skip_id):
    """Every other temporary tunnel the console lists as Live on the canary machines: its owner must not get a 5xx. A temporary tunnel is
    only a failure when the console still calls it Live after the visit (one being stopped is not a lie)."""
    started = time.monotonic()
    step = {"step": "browser_status_listed", "ok": True, "seconds": 0}
    try:
        listing = "/v1/tunnels?lifetime=temporary&state=active&limit=50"
        answers = api(cfg, [listing, "/v1/machines?limit=100"])
        mine = {m["id"] for m in items(answers["/v1/machines?limit=100"], "/v1/machines?limit=100") if str(m.get("alias", "")).startswith(cfg.machines)}
        live = [p for p in items(answers[listing], listing)
                if p.get("id") != skip_id and p.get("created_by_host_id") in mine and temporary_live(p) and p.get("stable_endpoint")]
    except RuntimeError as error:
        return {**step, "ok": False, "error": str(error)}
    live = live[:LISTED_MAX]
    step["checked"] = len(live)
    if not live:
        return step
    visits = [{"id": f"{stamp}-listed-{n}", "url": p["stable_endpoint"], "who": "owner", "engine": "chromium", "marker": MARKER,
               "expect": ["content", "signin", "stuck"]} for n, p in enumerate(live)]
    # pinned like every other visit (round robin over CANARY_EDGES): DNS could pick an edge this host cannot reach (anvit's own)
    hosts = {host_of(p["stable_endpoint"]): cfg.edges[n % len(cfg.edges)] for n, p in enumerate(live)}
    lines = browser(cfg, {"action": "visit", "shots": "/state/shots", "timeoutMs": VISIT_TIMEOUT * 1000, "visits": visits},
                    hosts=hosts, timeout=VISIT_TIMEOUT * len(visits) + 60)
    results = {line["id"]: line for line in lines if "id" in line}
    broken = {}
    for v, p in zip(visits, live):
        result = results.get(v["id"], {})
        if server_errors(result, host_of(p["stable_endpoint"])):
            broken[p["id"]] = (p, result)
    if not results:
        return {**step, "ok": False, "error": next((l["error"] for l in lines if "error" in l), "the browser printed no result")}
    if broken:
        again = api(cfg, [f"/v1/tunnels/{pid}" for pid in broken])
        still = []
        for pid, (p, result) in broken.items():
            status, data = again[f"/v1/tunnels/{pid}"]
            if status == 200 and temporary_live(data):
                still.append({"url": p["stable_endpoint"], "status": result.get("status"), "reference": result.get("reference", ""),
                              "screenshot": result.get("screenshot", ""), "hops": chain(result)})
        if still:
            step.update(ok=False, links=still, error='the console shows "Live" while its owner gets a 5xx: ' + "; ".join(
                f"{b['url']} HTTP {b['status']} ref={b['reference'] or 'none'}" for b in still)[:300])
    step["seconds"] = round(time.monotonic() - started)
    return step


# --- one run -------------------------------------------------------------------------------------------------------

def signin_due(now=None):
    try:
        return (now or time.time()) - float((STATE / "signin-attempt").read_text()) >= SIGNIN_EVERY
    except (OSError, ValueError):
        return True


def session_step(cfg):
    started = time.monotonic()
    lines = browser(cfg, {"action": "session", "emailFile": "/secret/email", "passwordFile": "/secret/password",
                          "signIn": signin_due()}, timeout=180)
    got = next((line for line in lines if "session" in line), {})
    if any(line.get("attempted") for line in lines):  # also from a container that never got to its result
        (STATE / "signin-attempt").write_text(str(time.time()))
    ok = got.get("session") in ("ok", "signed_in")
    step = {"step": "browser_session", "ok": ok, "seconds": round(time.monotonic() - started)}
    if got.get("session") == "signed_in":
        step["signed_in"] = True
    if not ok:
        step["error"] = got.get("error") or next((line["error"] for line in lines if "error" in line), "no session result")
    return step


def prune_shots(shots, keep=SHOTS_MAX):
    for old in sorted(shots.glob("*.png"), key=lambda p: p.stat().st_mtime)[:-keep]:
        old.unlink(missing_ok=True)


def run_steps(cfg, stamp, utc):
    steps = [session_step(cfg)]
    signed_in = steps[0]["ok"]
    temporary, marker = None, f"canary-{int(time.time())}-{os.getpid()}-b"
    started = time.monotonic()
    try:
        temporary = create_temporary(cfg, marker)
        steps.append({"step": "browser_temporary_create", "ok": True, "seconds": round(time.monotonic() - started), "url": temporary["url"]})
    except (RuntimeError, OSError, subprocess.TimeoutExpired) as error:
        steps.append({"step": "browser_temporary_create", "ok": False, "seconds": round(time.monotonic() - started),
                      "error": str(error)[-300:]})
    try:
        links = {"tunnel": (cfg.tunnel, MARKER)}
        if temporary:
            links["temporary"] = (temporary["url"], re.escape(marker))
        bad = {}
        for edge in cfg.edges:
            visits = []
            for link, (url, want_marker) in links.items():
                for who in ("out", "owner"):
                    for engine in cfg.engines:
                        if who == "owner" and not signed_in:
                            continue
                        visits.append({"id": f"{stamp}-{link}-{who}-{engine}-{edge}", "url": url, "who": who, "engine": engine,
                                       "marker": want_marker, "expect": [expected(cfg, who)]})
            started = time.monotonic()
            lines = browser(cfg, {"action": "visit", "shots": "/state/shots", "timeoutMs": VISIT_TIMEOUT * 1000, "visits": visits},
                            hosts={host_of(url): edge for url, _ in links.values()}, timeout=VISIT_TIMEOUT * len(visits) + 60)
            seconds = round(time.monotonic() - started)
            by_id = {line["id"]: line for line in lines if "id" in line}
            broke = next((line["error"] for line in lines if "error" in line and "id" not in line), "")
            for link in ("tunnel", "temporary"):
                for who in ("out", "owner"):
                    results = {}
                    for engine in cfg.engines:
                        result = by_id.get(f"{stamp}-{link}-{who}-{engine}-{edge}")
                        if result is None:
                            why = ("not run: no temporary tunnel" if link not in links else
                                   "not run: no console session" if who == "owner" and not signed_in else
                                   broke or "the browser printed no result")
                            result = {"final": "not_run", "status": 0, "error": why, "title": why}
                        elif link in links:
                            codes = server_errors(result, host_of(links[link][0]))
                            if codes:
                                bad.setdefault(link, []).append(f"{who} {engine} via {edge}: HTTP {codes[0]} ref={result.get('reference') or 'none'}")
                        results[engine] = result
                    steps.append(visit_step(cfg, link, who, edge, results, seconds, utc))
        if signed_in:
            steps += link_status(cfg, cfg.tunnel, temporary, bad)
            steps.append(listed_status(cfg, stamp, temporary and temporary["id"]))
        else:
            steps += [{"step": f"browser_status_{name}", "ok": False, "seconds": 0, "error": "not run: no console session"}
                      for name in ("tunnel", "temporary", "listed")]
    finally:
        if temporary:
            stop_temporary(cfg, temporary)
    return steps


def main(argv=None, env=None):
    argv = sys.argv[1:] if argv is None else argv
    cfg = Config(os.environ if env is None else env)
    STATE.mkdir(parents=True, exist_ok=True, mode=0o700)
    (STATE / "shots").mkdir(exist_ok=True, mode=0o700)
    with (STATE / "run.lock").open("a") as lock:  # the timer and an E2E row share the session and the machine
        end = time.monotonic() + 600
        while True:
            try:
                fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
                break
            except BlockingIOError:
                if time.monotonic() >= end:
                    print("another browser canary run held the lock for 10 minutes", file=sys.stderr)
                    return 2
                time.sleep(2)
        started, clock = canary.now(), time.monotonic()
        try:
            steps = run_steps(cfg, re.sub(r"\D", "", started), started)
        except Exception as error:  # a broken runner is one failed step, never a silent or green run
            steps = [{"step": "browser", "ok": False, "seconds": 0, "error": f"{type(error).__name__}: {error}"[:300]}]
        run = {"started": started, "finished": canary.now(), "seconds": round(time.monotonic() - clock, 1),
               "ok": all(s["ok"] for s in steps), "steps": steps, "group": "browser"}
        prune_shots(STATE / "shots")
        if "--no-record" not in argv:
            canary.record(run, canary.send_alert)
        print(json.dumps(run))
    return 0 if run["ok"] else 1


if __name__ == "__main__":
    sys.exit(main())
