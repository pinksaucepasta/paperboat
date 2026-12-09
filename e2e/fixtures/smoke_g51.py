"""G-51: runs checks of tools/device-smoke/fixture_checks.py (billing_checks.py, usage_categories.py) unchanged on the controller and maps
each one's receipt and step log into golden asserts.

The smoke makes its own throwaway accounts (final-<hex>@, deleted at its end), its own fixture machines in Docker on SMOKE_FIXTURE_HOST,
pays only on Stripe's test-mode pages and refunds/cancels through the sandbox host. The wrapper gives it the cell's own Linux host as the
fixture host, the build under test as the machine binary and a results directory inside the cell's evidence; it never reads the sandbox
key (only the setting names are passed on)."""
import dataclasses
import json
import os
import re
import signal
import subprocess
import sys
import threading
import time
from pathlib import Path

from e2e.core import config

SCRIPT = 'fixture_checks.py'
LINE = re.compile(r'^(PASS|FAIL) (\S+) (.*?) \| (.*)$')
LOG_PATH = re.compile(r'log (\S+\.log)')
INTERRUPT_WAIT = 600  # seconds the smoke gets after SIGINT to delete its accounts and containers
KEY_FILE = ('E2E_STRIPE_SANDBOX_KEY_FILE', 'SMOKE_STRIPE_SANDBOX_KEY_FILE')
HOST = ('E2E_STRIPE_SANDBOX_HOST', 'SMOKE_STRIPE_SANDBOX_HOST')


@dataclasses.dataclass
class Row:
    ok: bool
    cell: str
    step: str
    detail: str


@dataclasses.dataclass
class Result:
    check: str
    ok: bool
    detail: str
    seconds: int
    rows: list
    receipt: bool = True

    def failure(self):
        """What the cell prints when the check is not a PASS: the receipt's reason and every failed step."""
        failed = [f'{r.cell} {r.step} ({r.detail[:120]})' for r in self.rows if not r.ok]
        what = f'no receipt line: {self.detail}' if not self.receipt else self.detail
        return f'{self.check}: {what[:400]}' + (f'; failed steps: {"; ".join(failed)[:900]}' if failed else '')


def parse_receipt(output):
    """The {"check","status","detail","seconds"} line the smoke ends with, or None."""
    for line in reversed(output.strip().splitlines()):
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict) and 'check' in record and 'status' in record:
            return record
    return None


def parse_rows(text):
    """`PASS|FAIL cell step | detail` lines of the check's step log."""
    return [Row(m[1] == 'PASS', m[2], m[3], m[4]) for m in map(LINE.match, text.splitlines()) if m]


def read_rows(folder, check, detail):
    """The step log: the path the receipt names, else the newest log of this check in the cell's own results directory."""
    named = LOG_PATH.search(detail)
    path = Path(named[1]) if named else None
    if not (path and path.is_file()):
        found = sorted((Path(folder) / 'fixture-checks').glob(f'{check}-*.log'))
        path = found[-1] if found else None
    return parse_rows(path.read_text(errors='replace')) if path else []


def passed(result, fragment, at_least=1):
    """True when at least `at_least` steps whose name holds `fragment` ran and every one of them passed."""
    found = [row for row in result.rows if fragment in row.step]
    return len(found) >= at_least and all(row.ok for row in found)


def mark_missing(result, fragment, at_least=1):
    found = [row for row in result.rows if fragment in row.step]
    if len(found) < at_least:
        return f'{len(found)} step(s) named {fragment!r} ran, want {at_least}; the smoke step list changed or the check stopped early'
    bad = [f'{row.step}: {row.detail[:150]}' for row in found if not row.ok]
    return '; '.join(bad)


def environment(host, binary, results, tag, sabotage_key=False):
    """What the smoke is given: the cell's host and build; the Stripe sandbox settings by name (never the key); a results directory."""
    # TMPDIR: the smoke keeps each throwaway account's login under it, so a hard kill leaves them for delete_accounts
    env = dict(os.environ, TMPDIR=str(Path(results) / 'tmp'), SMOKE_RUN_TAG=tag, SMOKE_FIXTURE_HOST=str(host), SMOKE_FIXTURE_PB=str(binary), SMOKE_RESULTS_DIR=str(results),
               SMOKE_STRIPE_SANDBOX_HOST=config.setting(*HOST),
               SMOKE_STRIPE_SANDBOX_KEY_FILE=config.setting(*KEY_FILE),
               # the smoke reads these with ENV[...]: a missing one would be a FAIL receipt (KeyError), not a SETUP-FAIL
               SMOKE_CONSOLE_ORIGIN=config.console_origin(), SMOKE_OPERATOR_API=config.api_url(),
               SMOKE_PW_CHROMIUM=config.setting('SMOKE_PW_CHROMIUM', 'SMOKE_PW_CHROMIUM'))
    if sabotage_key:
        env['SMOKE_STRIPE_SANDBOX_KEY_FILE'] = str(Path(results) / 'no-such-sandbox-key')
    return env


def fixture_binary(device, manifest):
    """The build under test for the fixture host's architecture."""
    return device.binary_for_host(manifest)


class Runner:
    """Starts smoke checks (each in its own process), keeps them to a number at a time, and can interrupt them all."""

    def __init__(self, log, env, results, deadline, directory=None, parallel=3):
        """deadline: time.monotonic() by which every check has ended, so a slow one fails its step instead of the row timing out."""
        self.log, self.env, self.results, self.deadline = log, env, Path(results), deadline
        self.directory = Path(directory or config.DEVICE_SMOKE)
        self.gate = threading.BoundedSemaphore(parallel)
        self.running, self.lock, self.halted = [], threading.Lock(), False

    def run(self, check, timeout):
        """Runs `fixture_checks.py check`; a Result whatever happens (a timeout or a lost receipt is a failed Result)."""
        with self.gate:
            began = time.monotonic()
            left = int(self.deadline - began)
            timeout = min(timeout, left)
            if self.halted or left < 60:  # a check that cannot get a minute before the deadline is not started
                return Result(check, False, 'not started: the cell ended or its time ran out', 0, [], receipt=False)
            process = subprocess.Popen([sys.executable, str(self.directory / SCRIPT), check], cwd=self.directory, env=self.env,
                                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, stdin=subprocess.DEVNULL,
                                       start_new_session=True)
            with self.lock:
                self.running.append(process)
            try:
                output, why = process.communicate(timeout=timeout)[0], ''
            except subprocess.TimeoutExpired:
                why = f'no receipt within {timeout} s'
                output = self.interrupt(process)
            finally:
                with self.lock:
                    self.running.remove(process)
            self.log(f'{check} exit={process.returncode} {time.monotonic() - began:.0f}s\n{output[-2500:]}')
            return result_of(check, output, self.results, why, round(time.monotonic() - began))

    def interrupt(self, process):
        """SIGINT lets the smoke's own cleanup delete its accounts and containers; SIGKILL only when it does not finish."""
        try:
            os.killpg(process.pid, signal.SIGINT)
            return process.communicate(timeout=INTERRUPT_WAIT)[0]
        except (subprocess.TimeoutExpired, ProcessLookupError):
            try:
                os.killpg(process.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            return process.communicate()[0]

    def stop(self):
        with self.lock:
            self.halted = True
            live = [p for p in self.running if p.poll() is None]
        for process in live:
            self.interrupt(process)


def result_of(check, output, results, why='', seconds=0):
    receipt = parse_receipt(output)
    if receipt is None or receipt.get('check') != check:
        return Result(check, False, why or output.strip()[-300:], seconds, read_rows(results, check, ''), receipt=False)
    detail = str(receipt.get('detail', ''))
    rows = read_rows(results, check, detail)
    return Result(check, receipt['status'] == 'PASS' and not why, why or detail, int(receipt.get('seconds') or seconds), rows)


def require_docker(host):
    """SETUP-FAIL (anything raised in a setup is) when the fixture host cannot run containers."""
    host.run('sudo -n docker info --format {{.ServerVersion}}', timeout=90).ok()


def left(tag):
    """This cell's fixture containers only (fx-<label>-<tag><time>-<hex>), never another cell's on the same host."""
    return f"sudo -n docker ps -a --filter name=^fx-[a-z0-9-]*-{tag} --format '{{{{.Names}}}}'"


def clear(tag):
    return f"sudo -n docker ps -aq --filter name=^fx-[a-z0-9-]*-{tag} | xargs -r sudo -n docker rm -f"


def browser_env(env):
    """What fresh_account.mjs needs to run outside fixture_checks.py (which names them itself): the console origin and the
    browser, from the smoke's environment `env` (and the controller's settings)."""
    base = dict(os.environ, **(env or {}))
    origin = base.get('SMOKE_CONSOLE_ORIGIN') or config.console_origin()
    chromium = base.get('SMOKE_PW_CHROMIUM') or config.setting('SMOKE_PW_CHROMIUM', 'SMOKE_PW_CHROMIUM')
    out = dict(base, ORIGIN=origin, PW_CHROMIUM=os.path.expanduser(chromium))
    if base.get('SMOKE_PW_MODULE'):
        out['PW_MODULE'] = os.path.expanduser(base['SMOKE_PW_MODULE'])
    return out


def delete_accounts(results, directory=None, env=None):
    """Deletes the throwaway accounts whose login a killed smoke left in this cell's TMPDIR (each by its own session: exact
    account). `env`: the smoke's environment (its browser settings; on 2026-12-08 this ran without ORIGIN and PW_CHROMIUM
    and left an account behind)."""
    left = []
    states = sorted((Path(results) / 'tmp').glob('fx-*/state.json'))
    run_env = browser_env(env) if states else None
    for state in states:
        done = subprocess.run(['node', 'fresh_account.mjs', 'delete', str(state.parent)], cwd=directory or config.DEVICE_SMOKE,
                              env=dict(run_env, STATE=str(state)), capture_output=True, text=True, timeout=300)
        left += [state.parent.name] if done.returncode else []
    if left:
        raise RuntimeError(f'throwaway accounts NOT deleted, logins kept in {Path(results) / "tmp"}: {left}')
