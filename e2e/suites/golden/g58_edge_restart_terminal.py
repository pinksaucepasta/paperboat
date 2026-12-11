"""G-58: a console terminal shows every line printed while the edge it goes through restarted: no gap, no duplicate.

The edge is the one the terminal's browser ticket names (`edge_node_id`), found by the node id pbh gives its edge
container (PAPERBOAT_SENTRY_NODE) on the regions of the release config (deploy/release.example.json). Coordinator
authorization (2026-12-09): restart only that edge container (`pbh restart edge`), never a relay, never a drain, never the
database or server; once per run (core/plan.py `once`); its logs are saved first; then the edge's health
(deploy/check-edges.sh style) and the region canaries (deploy/canary_nodes.py) must be green, and a red canary run in the
window is recorded as caused by this row. The row refuses (FAIL) when the edge cannot be told or is the only edge.

The driver (browser/g58_edge_term.mjs) and this body talk through files in the session's output directory on the browser
runner: edge.json (driver) -> go -> printing (driver) -> restarted | abort.
"""
import collections
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import threading
import time

from e2e.core import platforms as P, verdict as V
from e2e.core.meta import golden

SHAPE = 'a JSON object with non-empty "regions" (each with "name" and an ssh "host") and "vantages" (each with "name" and an ssh "host"), like deploy/release.example.json'
LINES = 400        # 0.5 s apart: 200 s of output; the restart starts within about a minute of the first line
DEAD = ('denied', 'closed', 'transport-error')  # phases a terminal does not leave by itself
NODE = re.compile(r'node_[0-9a-f-]{36}')
EDGE = "--filter 'name=paperboat-pbh-.*-edge'"  # pbh's edge container (deploy/check-edges.sh)
# only the one env line leaves the host
NODE_SCAN = (f"docker ps -q {EDGE} | xargs -r docker inspect --format '{{{{range .Config.Env}}}}{{{{println .}}}}{{{{end}}}}'"
             " | grep -x 'PAPERBOAT_SENTRY_NODE=node_[0-9a-f-]*'")
LOGS = 'pbh logs edge --since {since} --lines 10000'
RESTART = 'pbh restart edge'
RUNNING = f"docker inspect -f '{{{{.State.Running}}}}' $(docker ps -q {EDGE})"
METRICS = "curl -s --max-time 5 http://127.0.0.1:7278/metrics | grep -x 'paperboat_reporting_enabled [01]'"
CANARY = 'tail -n 30 /var/lib/paperboat-probe/canary/history.jsonl'  # deploy/canary_nodes.py STATE
REFUSALS = ('edge_control_request_failed', 'edge_route_reconcile_failed', 'runtime_route_attach_refused',
            'carrier_connection_failed')
CANARY_BOUND = 600  # a run a minute that takes about 100 s: a green one started after the restart within 10 min


def remote(host, script, timeout=120):
    """(exit code, stdout and stderr) of a script on a release-config host (root over ssh, as deploy/release.py)."""
    try:
        done = subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=10', host, script],
                              capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return 124, f'timed out after {timeout}s'
    return done.returncode, done.stdout + done.stderr


def now():
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())  # the canary history's own format (tools/probe/canary.py)


def config_path():
    """The operator-local release config: $E2E_RELEASE_CONFIG, else ~/.config/paperboat-release/release.json.
    Resolved per call so a caller (a selftest) can point the env var at its own file."""
    return Path(os.environ.get('E2E_RELEASE_CONFIG') or Path.home() / '.config' / 'paperboat-release' / 'release.json')


def release_config():
    path = config_path()
    try:
        config = json.loads(path.read_text())
    except (OSError, ValueError) as problem:
        raise V.SetupError(f'no usable release config at {path} (set E2E_RELEASE_CONFIG to its path or place it '
                           f'there): it must be {SHAPE}: {problem}') from None
    if not config.get('regions') or not config.get('vantages'):
        raise V.SetupError(f'{path} (E2E_RELEASE_CONFIG) names no regions or vantages: it must be {SHAPE} '
                           f'(have regions: {bool(config.get("regions"))}, vantages: {bool(config.get("vantages"))})')
    return config


def session_edge(config, node):
    """The release region whose running edge is `node`; CheckFailed (the row refuses) when that cannot be told or no
    other edge serves."""
    if not NODE.fullmatch(node or ''):
        raise V.CheckFailed(f'refused: the browser ticket named no usable edge node ({node!r}); nothing restarted')
    nodes = {}
    for region in config['regions']:
        code, out = remote(region['host'], NODE_SCAN, 60)
        for line in out.splitlines() if code == 0 else ():
            nodes[line.split('=', 1)[1]] = region
    names = ', '.join(f'{found} ({region["name"]})' for found, region in sorted(nodes.items())) or 'none'
    if node not in nodes:
        raise V.CheckFailed(f'refused: the session\'s edge {node} runs on no release region (edges found: {names}); '
                            'nothing restarted')
    if len(nodes) < 2:
        raise V.CheckFailed(f'refused: the session\'s edge {node} ({nodes[node]["name"]}) is the only edge serving; '
                            'nothing restarted')
    return nodes[node]


def ranges(numbers):
    """'3-5, 9' of sorted numbers."""
    parts, start = [], None
    for i, n in enumerate(numbers):
        start = n if start is None else start
        if i + 1 == len(numbers) or numbers[i + 1] != n + 1:
            parts.append(f'{start}-{n}' if start != n else str(n))
            start = None
    return ', '.join(parts)


def sequence_problems(numbers, lines):
    """What is wrong with 1..lines as the terminal shows them: missing ranges, duplicates, order."""
    problems, counted = [], collections.Counter(numbers)
    missing = [n for n in range(1, lines + 1) if n not in counted]
    if missing:
        problems.append(f'{len(missing)} of {lines} printed lines missing: {ranges(missing)}')
    twice = sorted(n for n, count in counted.items() if count > 1)
    if twice:
        problems.append(f'lines shown more than once: {ranges(twice)}')
    elif numbers != sorted(numbers):
        at = next(i for i in range(1, len(numbers)) if numbers[i] < numbers[i - 1])
        problems.append(f'lines out of order: {numbers[at - 1]} before {numbers[at]}')
    return problems


def terminal_problems(result, lines):
    """Every way the driver's reading of the terminal after the restart fails the row."""
    problems = []
    before, after = result.get('before') or {}, result.get('after') or {}
    for name in ('reconnects', 'replays'):
        try:
            grew = int(after.get(name)) - int(before.get(name) or 0)
        except (TypeError, ValueError):
            grew = None
        if not grew or grew < 1:
            problems.append(f'data-terminal-{name} went from {before.get(name)!r} to {after.get(name)!r}, want 1 more or '
                            'more')
    if after.get('gaps') != '0':
        problems.append(f'data-terminal-gaps is {after.get("gaps")!r}, want "0"')
    if result.get('numbers') is None:
        problems.append('.terminal-host has no paperboatTerminalText(): the console lacks the gapless replay change')
    else:
        problems += sequence_problems(result['numbers'], lines)
    dead = sorted(set(result.get('phases') or ()) & set(DEAD))
    if dead or result.get('phase') != 'attached':
        problems.append(f'phases seen {sorted(result.get("phases") or ())}, last {result.get("phase")!r}: a dead end')
    if result.get('echo'):
        problems.append(f'a marker typed after the reconnect: {result["echo"]}')
    if result.get('serverErrors'):
        problems.append('5xx: ' + '; '.join(f'{e.get("status")} {e.get("method")} {e.get("url")} {e.get("reference", "")}'
                                            for e in result['serverErrors'][:5]))
    return problems


def refusals(log):
    """{kind: count} of check-edges.sh's failure lines in an edge log; a removed machine's carrier refusal is excused."""
    counted = collections.Counter()
    for line in log.splitlines():
        for kind in REFUSALS:
            if kind in line and '"reason":"unknown_machine"' not in line:
                counted[kind] += 1
    return dict(counted)


class Driver(threading.Thread):
    """The browser driver, run beside the body: result() is its value or raises its failure."""

    def __init__(self, call):
        super().__init__(daemon=True)
        self.call, self.value, self.error = call, None, None

    def run(self):
        try:
            self.value = self.call()
        except BaseException as problem:  # handed to the body by result()
            self.error = problem

    def result(self, timeout):
        self.join(timeout)
        if self.is_alive():
            raise V.CheckFailed(f'the browser driver did not end within {timeout}s')
        if self.error:
            raise self.error
        return self.value


class Handshake:
    """Files in the session's output directory on the browser runner."""

    def __init__(self, t, session, driver):
        self.t, self.session, self.driver = t, session, driver
        self.path = lambda name: shlex.quote(f'{session.out}/{name}')

    def wait(self, name, timeout, what):
        """The file's text once the driver wrote it; the driver's own failure if it ended first."""
        def probe():
            if not self.driver.is_alive():
                return 'ended'
            code, out, _ = self.session.runner.ssh(f'cat {self.path(name)}', timeout=30)
            return code == 0 and out
        got = self.t.wait_until(probe, timeout, what, interval=2)
        if not self.driver.is_alive():
            self.driver.result(0)
            raise V.CheckFailed(f'the browser driver ended before {what}')
        return got

    def say(self, name, text=''):
        """Never raises: it also runs on the way out of a failed step, whose error must stay the one reported."""
        code, _, err = self.session.runner.ssh(f'umask 077; printf %s {shlex.quote(text)} > {self.path(name)}', timeout=30)
        if code:
            self.t.log(f'could not write {name} for the browser driver (exit {code}): {err.strip()[-200:]}')


def keep(t, name, text):
    directory = t.dir / 'evidence' / 'g58'
    directory.mkdir(parents=True, exist_ok=True)
    (directory / name).write_text(t.redact(text))
    t.log(f'kept evidence/g58/{name} ({len(text)} characters)')


def edge_health(t, region, restarted_at):
    """check-edges.sh's checks of one edge after the restart: running, /metrics reporting=1, and no control, attach or
    carrier failure in its log since the restart."""
    def healthy():
        code, out = remote(region['host'], RUNNING, 60)
        assert code == 0 and out.split() == ['true'], f'edge container running: {out.strip()[-200:]!r}'
        code, out = remote(region['host'], METRICS, 60)
        assert out.strip() == 'paperboat_reporting_enabled 1', f'edge /metrics reporting: {out.strip()[-200:]!r}'
        return True
    t.wait_until(healthy, 120, f'the {region["name"]} edge is running and reporting')
    code, log = remote(region['host'], LOGS.format(since=f'{int(time.time() - restarted_at) + 30}s'), 60)
    keep(t, f'edge-{region["name"]}-after.log', log)
    t.check(code == 0, f'reading the {region["name"]} edge log after the restart failed (exit {code})')
    t.equal(refusals(log), {}, f'{region["name"]} edge failures since the restart (deploy/check-edges.sh)')


def canaries_green(t, config, region, began):
    """Every node's canary has a green run that started after the restart; its red runs since `began` are recorded as
    this row's doing (each node's canary tests the next node, so the restarted edge shows on another node's)."""
    after = now()
    runs = {}

    def green():
        for vantage in config['vantages']:
            code, out = remote(vantage['host'], CANARY, 60)
            runs[vantage['name']] = [json.loads(line) for line in out.splitlines() if code == 0 and line.startswith('{')]
        late = [name for name, found in runs.items()
                if not any(run.get('started', '') >= after and run.get('ok') is True for run in found)]
        assert not late, f'no green canary run started after {after} on {", ".join(late)}'
        return True
    try:
        t.wait_until(green, CANARY_BOUND, 'every region canary is green after the edge restart', interval=20)
    finally:
        red = {name: [run for run in found if run.get('started', '') >= began and run.get('ok') is not True]
               for name, found in runs.items()}
        red = {name: found for name, found in red.items() if found}
        if red:
            keep(t, 'canary-blips.json', json.dumps({'caused_by': f'G-58 restarted the {region["name"]} edge at {began}',
                                                     'red_runs': red}, indent=1))
            t.note('canary_blip', f'red canary runs on {", ".join(sorted(red))} since {began}: caused by G-58\'s '
                                  f'{region["name"]} edge restart')


@golden('G-58', title='Console terminal: no gap after its edge restarts (one cell per run)',
        platforms=(P.LINUX,),
        asserts=['the browser ticket names the session\'s edge, a release region runs it and another edge serves too',
                 'the edge\'s logs are saved, then only its container restarts (pbh restart edge)',
                 'the open page reconnects (reconnects and replays grow) and is attached again within 120 s',
                 'every printed line 1..400 is in paperboatTerminalText() exactly once and in order; gaps reads 0',
                 'a marker typed after the reconnect echoes; no dead-end phase; no 5xx',
                 'the edge runs and reports, its log since the restart has no control/attach/carrier failure, and every '
                 'region canary is green after it (a red run in the window is recorded as caused by this row)'],
        timeout=1800, needs=['account', 'devices:1', 'browser'],
        breaks={'printer-skips': 'the printer leaves out line 7, so the terminal shows a gap the edge did not cause'},
        proof_pending='not run live yet: restarts a production edge, run only in the coordinator\'s full E2E')
def run(t):
    config = release_config()
    account = t.account()
    session = t.browser(account, name='edgeterm')
    machine = t.machine(account, 'host')
    args = {'machineId': machine.machine_id, 'tag': t.tag, 'lines': LINES, 'skip': 7 if t.broken('printer-skips') else 0}
    driver = Driver(lambda: session.run('g58_edge_term', args=args, timeout=1200))
    driver.start()
    files = Handshake(t, session, driver)
    region, began, restarted_at = None, None, None
    try:
        with t.step('the browser ticket names the session\'s edge; a release region runs it and another edge serves'):
            ticket = json.loads(files.wait('edge.json', 240, 'the terminal is attached and its edge known'))
            region = session_edge(config, ticket.get('edge'))
            t.note('session_edge', f'{ticket.get("edge")} ({region["name"]}) via {ticket.get("host")}')
        files.say('go')
        with t.step('the printer runs; the edge\'s logs are saved first'):
            files.wait('printing', 90, 'the printer runs')
            began = now()
            # bounded at 60 s, so the restart starts well inside the printer's 200 s
            code, log = remote(region['host'], LOGS.format(since='30m'), 60)
            keep(t, f'edge-{region["name"]}-before.log', log)
            t.check(code == 0, f'saving the {region["name"]} edge log failed (exit {code}); nothing restarted')
        restarted_at = time.time()
        with t.step(f'only the {region["name"]} edge container restarts ({RESTART})', independent=True):
            code, out = remote(region['host'], RESTART, 200)
            t.log(f'{region["name"]}: {RESTART} exit={code} {out.strip()[-300:]}')
            t.check(code == 0, f'{RESTART} on {region["name"]} failed (exit {code}): {out.strip()[-300:]}')
    finally:
        if driver.is_alive():
            files.say('restarted' if restarted_at else 'abort', 'restarted' if restarted_at else 'the row stopped first')
        if not restarted_at:
            driver.join(60)
    with t.step('the open terminal shows every line printed while the edge was down, and stays live', independent=True):
        result = driver.result(1100)
        keep(t, 'terminal.json', json.dumps({key: value for key, value in result.items() if key != 'numbers'}, indent=1))
        problems = terminal_problems(result, LINES)
        t.check(not problems, '; '.join(problems))
    with t.step(f'the {region["name"]} edge is healthy after the restart', independent=True):
        edge_health(t, region, restarted_at)
    with t.step('the region canaries are green after the restart', independent=True):
        canaries_green(t, config, region, began)
