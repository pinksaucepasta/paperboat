#!/usr/bin/env python3
"""F15-01: doctor is healthy only when terminal and exec work, explains a stopped daemon, and --repair fixes it."""
import argparse
import json
from pathlib import Path
import subprocess
import time
import uuid

import windows_target
import winhost

PB = winhost.pb_path()


def run(*args, timeout=90):
    result = winhost.pb_text(PB, args, timeout=timeout, stdin=subprocess.DEVNULL)
    return result.returncode, result.stdout, result.stderr


def doctor(*flags):
    code, out, _ = run('doctor', *flags, '--json')
    return json.loads(out)


def exec_works(target):
    return run('exec', target, '--', *windows_target.true_argv(PB, target), timeout=60)[0] == 0


def terminal_works(target):
    """A real PTY session starts, answers and ends cleanly (the same path a user takes)."""
    from terminal_lifecycle import Terminal
    from session_cleanup import cleanup
    name = 'smoke-doctor-' + str(int(time.time()))
    terminal = Terminal(winhost.terminal_argv(PB, ['connect', target, '--name', name, '--status-bar', 'off']), env=winhost.terminal_env(PB))
    try:
        if windows_target.is_windows(PB, target):  # cmd.exe under ConPTY: no bracketed paste, no stty, exit ends it
            terminal.wait_windows_prompt()
            token = 'PB_READY_' + uuid.uuid4().hex
            terminal.send(windows_target.typed_marker(token) + '\r')
            terminal.expect(token, timeout=60)
            terminal.send('exit\r')
        else:
            terminal.expect(b'\x1b[?2004h', timeout=60)
            terminal.expect(terminal.marker('READY', 'stty -echo; '), timeout=30)
            terminal.send(b'\x04')
        return terminal.wait_exit(15) == 0
    except Exception:
        return False
    finally:
        terminal.close()
        try:
            cleanup(PB if winhost.device() else str(PB), target, name)
        except Exception:
            pass


def wait_for(predicate, seconds, step):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(3)
    raise RuntimeError(step + ' did not happen within ' + str(seconds) + 's')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('target')
    args = parser.parse_args()
    healthy = doctor()
    # All three are evaluated: a not-healthy doctor must not hide a dead exec or terminal.
    state = {'doctor': healthy['overall'] == 'healthy', 'exec': exec_works(args.target), 'terminal': terminal_works(args.target)}
    if not all(state.values()):
        raise RuntimeError('machine must start healthy with working terminal and exec; failing: ' +
                           ', '.join(name for name, ok in state.items() if not ok))
    if healthy['needs_action'] or any(c['status'] in ('warning', 'fail') for c in healthy['checks']):
        raise RuntimeError('healthy doctor reported a problem')
    if run('service', 'stop')[0]:
        raise RuntimeError('could not stop the daemon service for the failure case')
    try:
        # Contract (cli/cmd/pb/doctor_command.go): pb doctor never starts anything. With the service stopped it
        # reports that as a failure, names pb service start, and the next run still finds it stopped.
        for _ in range(2):
            daemon = next(c for c in doctor()['checks'] if c['code'] == 'daemon')
            if daemon['status'] != 'fail' or daemon.get('fix') != 'pb service start':
                raise RuntimeError('doctor did not report the stopped service with its fix: ' + str(daemon))
        code, out, err = run('doctor')
        if code != 1 or 'pb service start' not in out:
            raise RuntimeError('doctor did not name the command for a stopped service (exit %s)' % code)
    finally:
        if run('service', 'start')[0]:
            run('doctor', '--repair')
    wait_for(lambda: doctor()['overall'] == 'healthy', 90, 'recovery after pb service start')
    wait_for(lambda: exec_works(args.target), 90, 'exec after repair')
    wait_for(lambda: terminal_works(args.target), 90, 'terminal after repair')
    print(json.dumps({'check': 'doctor-lifecycle', 'target': args.target, 'status': 'PASS',
                      'healthy_requires_terminal_and_exec': True, 'failure_explained': True, 'repair_recovers': True}),
          flush=True)


if __name__ == '__main__':
    main()
