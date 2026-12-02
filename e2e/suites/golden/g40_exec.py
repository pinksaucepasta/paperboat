"""G-40: pb exec can be stopped (--timeout, Ctrl-C), runs for over 30 minutes, and `pb ping` / `pb wait` report real readiness.

Wraps the existing device-smoke checks (tools/device-smoke exec_cancel.py, exec_lifecycle.py --check readiness, exec_long.py)
against this cell's own account and machines (e2e/fixtures/smokerun.py)."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smokerun
from e2e.suites.golden import common

LONG_SECONDS = 1801  # F4-02: more than 30 minutes
SCRIPTS = ('exec_cancel', 'exec_lifecycle', 'exec_long')


@golden('G-40', title='pb exec: timeout, Ctrl-C, a 30+ minute command, pb ping and pb wait', platforms=P.HOSTS,
        asserts=['`pb exec --timeout 15s` ends a sleeping remote command with exit 124 and one exec_timeout event, and the remote process is gone',
                 'Ctrl-C on `pb exec` ends it with exit 130 and one exec_canceled event, and the remote process is gone',
                 '`pb ping --count 2` reaches the exact machine twice and reports each sample\'s path and round-trip time; `pb wait --for runtime|transport|ssh` each end ready for it',
                 f'a command that runs {LONG_SECONDS} s (over 30 minutes) returns its final output and exit 0',
                 'none of it changes the client machine\'s enrolled identity'],
        timeout=3300, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': 'the target is taken offline (every Paperboat service stopped) before the first check'})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    with t.setup('copy the smoke checks to the client machines'):
        staged = {client.label: smokerun.stage(client, *SCRIPTS) for client, _ in directions}
    if t.broken('daemon-stopped'):
        directions[0][1].go_offline()

    def check(client, target, script, args, name, seconds):
        return smokerun.run(t, client, staged[client.label], script, [target.name, *args], name, seconds)

    for client, target in directions:
        label = f'{client.platform} -> {target.platform}'
        with t.step(f'timeout and Ctrl-C stop the remote process ({label})', independent=True):
            found = check(client, target, 'exec_cancel', [], 'exec-cancel', 600)
            t.equal(found.get('phases'), ['timeout', 'ctrl_c', 'remote_process_stopped'], 'phases the check went through')
            t.equal(found.get('enrollment_unchanged'), True, 'enrolled identity unchanged')
        with t.step(f'pb ping and pb wait ({label})', independent=True):
            found = check(client, target, 'exec_lifecycle', ['--check', 'readiness'], 'readiness-main', 600)
            t.equal(found.get('enrollment_unchanged'), True, 'enrolled identity unchanged')

    client, target = directions[0]
    with t.step(f'a command running {LONG_SECONDS} s returns its output ({client.platform} -> {target.platform})',
                independent=True):
        found = check(client, target, 'exec_long', ['--seconds', LONG_SECONDS], 'exec-long', LONG_SECONDS + 600)
        t.equal(found.get('seconds'), LONG_SECONDS, 'seconds the command ran')
        t.equal(found.get('final_marker'), True, 'final output arrived')
        t.equal(found.get('enrollment_unchanged'), True, 'enrolled identity unchanged')
