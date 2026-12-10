"""`pb daemon start` for the rows that install a machine: it starts the stopped daemon, then does nothing when it runs.
Not a test module."""
from e2e.fixtures import product_checks
from e2e.suites.golden import lifecycle


def check(t, account, device, name):
    """Stop the daemon the way the row's platform does, `pb daemon start` brings it back Online, a second one changes
    nothing (the same host child process stays). Leaves the daemon running."""
    device.daemon_stop()
    started = device.pb('daemon', 'start', timeout=300)
    problems = product_checks.daemon_start_problems(started.code, started.output, already=False)
    t.check(not problems, '; '.join(problems))
    lifecycle.wait_online(t, account, name)
    first = lifecycle.host_up(t, device, f'host child running after pb daemon start on {device.label}')
    again = device.pb('daemon', 'start', timeout=300)
    problems = product_checks.daemon_start_problems(again.code, again.output, already=True)
    t.check(not problems, '; '.join(problems))
    t.equal(device.host_state()['pid'], first['pid'], 'the host child process after a second pb daemon start')
