#!/usr/bin/env python3
"""The billing checks (billing_checks.py), each with its own throwaway machines.

usage: fixture_checks.py billing-...   (billing_checks.CHECKS)
Each check makes its machines in Docker containers on SMOKE_FIXTURE_HOST (fixture_machine.sh: paired as the account of a
stored console session), runs against them and revokes them on every exit path.
Prints one JSON receipt line {"check", "status": PASS|FAIL, "detail", "seconds"}; exit 0 only for PASS.
"""
import contextlib
import json
import os
from pathlib import Path
import secrets
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import traceback

import ct_env
from results_dir import results_dir

HERE = Path(__file__).resolve().parent
ENV = os.environ
HOST = ENV.get('SMOKE_FIXTURE_HOST', '')
DOCKER = ct_env.CT_DOCKER
PB = '/usr/local/bin/pb'


def path(key):
    return os.path.expanduser(ENV[key])


def run(argv, timeout=120, stdin=None, check=True, env=None):
    done = subprocess.run(argv, capture_output=True, text=True, timeout=timeout, input=stdin, env=env, stdin=None if stdin is not None else subprocess.DEVNULL)
    if check and done.returncode:
        raise RuntimeError('%s failed (%d): %s' % (argv[0], done.returncode, (done.stdout + done.stderr)[-2500:]))
    return done


def remote(command, **kw):
    return run(['ssh', '-o', 'BatchMode=yes', HOST, command], **kw)


def docker_exec(host, name, command, user='root', timeout=600, check=True):
    """A command in the fixture container as `user` (setup the test user cannot do)."""
    return run(['ssh', '-o', 'BatchMode=yes', host, '%s exec -u %s %s sh -c %s' % (DOCKER, user, name, shlex.quote(command))],
               timeout=timeout, check=check)


class Machines(contextlib.ExitStack):
    """Throwaway fixture machines of one run; every one is revoked and removed when the block ends."""

    def __init__(self):
        super().__init__()
        self.run_id = '%s%s-%s' % (os.environ.get('SMOKE_RUN_TAG', ''), time.strftime('%H%M%S', time.gmtime()), secrets.token_hex(2))
        self.leftovers = []  # what a cleanup step could not remove: reported with the result, never hidden
        self.env = dict(os.environ, ORIGIN=ENV['SMOKE_CONSOLE_ORIGIN'], PW_CHROMIUM=path('SMOKE_PW_CHROMIUM'), SMOKE_CT_DOCKER=DOCKER,
                        **({'PW_MODULE': path('SMOKE_PW_MODULE')} if ENV.get('SMOKE_PW_MODULE') else {}),
                        **{k: ENV[k] for k in ('SMOKE_BROWSER_HOST', 'SMOKE_BROWSER_BIN') if ENV.get(k)})  # remote_chrome.sh

    def machine(self, label, state_key=None, state=None, binary=None, zone=None, host=None, name=None):
        """(name, machine id, prefix) of a machine paired as the account of the stored session (a setting, or a state file path);
        prefix runs a command there (stdin passes). binary: the build to install (default SMOKE_FIXTURE_PB); zone: its local time zone."""
        host, name = host or HOST, name or 'fx-%s-%s' % (label, self.run_id)
        env = dict(self.env, **({'SMOKE_CT_TZ': zone} if zone else {}))
        done = run([str(HERE / 'fixture_machine.sh'), 'up', host, name, binary or path('SMOKE_FIXTURE_PB'), state or path(state_key)], timeout=900, check=False, env=env)
        if done.returncode:
            self.callback(self._down, host, name)
            raise RuntimeError('fixture machine %s: %s' % (name, done.stderr.strip()[-300:]))
        made = json.loads(done.stdout.strip().splitlines()[-1])
        self.callback(self._down, host, name, made['machine_id'])
        return name, made['machine_id'], made['prefix'].replace(' exec ', ' exec -i ', 1)

    def _down(self, host, name, *machine_id):
        done = run([str(HERE / 'fixture_machine.sh'), 'down', host, name, *machine_id], check=False, env=self.env, timeout=300)
        if done.returncode:
            self.leftovers.append('fixture machine %s NOT revoked: %s' % (name, done.stderr.strip()[-150:]))

    def at(self, prefix, command, **kw):
        return run(shlex.split(prefix) + ['bash -lc ' + shlex.quote(command)], **kw)

    def node(self, script, *args, state=None, check=True, timeout=600):
        return run(['node', str(HERE / script), *args], env=dict(self.env, **({'STATE': state} if state else {})), check=check, timeout=timeout)

    def account(self, label):
        """(email, console session state file) of a new throwaway account (fresh_account.mjs); deleted, with its login files, when the block ends.
        The sign-up code mail sometimes never arrives: one more account is tried then (the abandoned one has no session to delete)."""
        for attempt in (1, 2):
            directory = str(Path(tempfile.gettempdir()) / ('fx-%s-%s-%d' % (label, self.run_id, attempt)))
            try:
                self.node('fresh_account.mjs', 'signup', directory, state=directory + '/state.json')
            except RuntimeError:
                shutil.rmtree(directory, ignore_errors=True)
                if attempt == 2:
                    raise
                continue
            self.callback(self._delete_account, directory)  # registered before anything uses the account, so it runs after all of it
            return json.loads(Path(directory, 'account.json').read_text())['email'], directory + '/state.json'

    def _delete_account(self, directory):
        done = self.node('fresh_account.mjs', 'delete', directory, state=directory + '/state.json', check=False)
        if done.returncode:
            self.leftovers.append('throwaway account NOT deleted, its login stays in %s: %s' % (directory, (done.stdout + done.stderr)[-150:].strip()))
        else:
            shutil.rmtree(directory, ignore_errors=True)


def stage(prefix):
    """The harness scripts in ~/d of the machine."""
    packed = subprocess.run(['tar', '-C', str(HERE), '-cf', '-'] + sorted(p.name for p in HERE.glob('*.py') if not p.name.startswith('test_')),
                            capture_output=True, check=True).stdout
    subprocess.run(shlex.split(prefix) + ['bash -c ' + shlex.quote('rm -rf d && mkdir d && tar -xf - -C d')], input=packed, capture_output=True, check=True, timeout=120)


def ready(prefix, name, seconds=420):
    """The fresh machine can run a command on itself: its account sync (machine list, native path) is done."""
    deadline, last = time.monotonic() + seconds, ''
    while time.monotonic() < deadline:
        done = run(shlex.split(prefix) + ['%s exec %s -- true' % (PB, name)], check=False, timeout=90)
        if not done.returncode:
            return
        last = (done.stdout + done.stderr)[-200:]
        time.sleep(10)
    state = run(shlex.split(prefix) + ['bash -lc ' + shlex.quote('%s status 2>&1 | grep -E "Daemon|Runtime|Path|Health" | head -8' % PB)], check=False, timeout=60).stdout
    raise RuntimeError('the fresh machine %s never became usable within %d s: %s [pb status: %s]' % (name, seconds, last, ' '.join(state.split())))


def on_machine(prefix, script, args, timeout):
    """Run a staged script on the machine; returns (exit code, output)."""
    done = run(shlex.split(prefix) + ['bash -lc ' + shlex.quote('cd d && timeout %d python3 %s %s' % (timeout, script, ' '.join(map(shlex.quote, args))))],
               check=False, timeout=timeout + 60)
    return done.returncode, done.stdout + done.stderr


def keep(check, text):
    """The check's full output in the results directory (mode 600); returns its path for the receipt."""
    folder = results_dir(__file__) / 'diagnostics'
    folder.mkdir(parents=True, exist_ok=True)
    path = folder / ('%s-%s.log' % (check, time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())))
    path.write_text(text)
    path.chmod(0o600)
    return str(path)


def last_json(output):
    for line in reversed(output.strip().splitlines()):
        try:
            record = json.loads(line)
        except ValueError:
            continue
        if isinstance(record, dict):
            return record
    return {}


def main(argv):
    import billing_checks  # it imports this module, so only here
    checks = billing_checks.CHECKS
    if len(argv) != 2 or argv[1] not in checks:
        print(__doc__, file=sys.stderr)
        return 2
    began = time.monotonic()
    try:
        with Machines() as m:
            try:
                ok, detail = checks[argv[1]](m)
            except Exception as error:  # noqa: BLE001 the fixture failed: a FAIL with the reason, never a silent skip
                ok, detail = False, '%s: %s log %s' % (type(error).__name__, error, keep(argv[1], traceback.format_exc()))
        if m.leftovers:  # a record that stays behind is a harness failure, whatever the check said
            ok, detail = False, '%s; LEFT BEHIND: %s log %s' % (detail[:200], '; '.join(m.leftovers), keep(argv[1], '\n'.join(m.leftovers)))
    except Exception as error:  # noqa: BLE001 a cleanup step raised
        ok, detail = False, '%s: %s log %s' % (type(error).__name__, error, keep(argv[1], traceback.format_exc()))
    print(json.dumps({'check': argv[1], 'status': 'PASS' if ok else 'FAIL', 'detail': detail[:400], 'seconds': round(time.monotonic() - began)}), flush=True)
    return 0 if ok else 1


if __name__ == '__main__':
    sys.modules.setdefault('fixture_checks', sys.modules[__name__])
    sys.exit(main(sys.argv))
