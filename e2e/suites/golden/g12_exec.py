"""G-12: pb exec returns the remote output and exit code, forwards stdin, and fails clearly when the machine is off."""
import re
import time

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.suites.golden import common

# The server's presence bound is 90 s (OfflineAfter) and exec waits out a 15 s blip before it reports.
OFFLINE_BOUND = 90


@golden('G-12', title='pb exec: output, exit code, stdin, offline error', platforms=P.HOSTS,
        asserts=['`pb exec <m> -- sh -c "echo hi; exit 7"` prints hi and exits 7',
                 'stdin piped into pb exec arrives on the target byte for byte',
                 'with the target offline: exit 255 within 90 s and a message that names the cause'],
        timeout=900, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': "the target is taken offline (every Paperboat service stopped) before the first exec"})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)

    for client, target in directions:
        label = f'{client.platform} -> {target.platform}'
        if t.broken('daemon-stopped'):
            target.go_offline()
            t.cleanup(target.come_online, f'bring {target.label} back online after the sabotaged stop')
        with t.step(f'output and exit code ({label})', independent=True):
            result = client.pb('exec', target.name, '--timeout', '60s', '--',
                               *common.posix_or(target, 'echo hi; exit 7', 'echo hi& exit /b 7'), timeout=120)
            t.equal(result.code, 7, f'exit code ({result.stderr[-600:]})')
            t.equal(result.stdout.replace('\r\n', '\n').strip(), 'hi', 'stdout')
        with t.step(f'piped stdin ({label})', independent=True):
            sent = f'PB_STDIN_{t.unique("in")}'
            argv = (['powershell', '-NoProfile', '-NonInteractive', '-Command', '[Console]::In.ReadToEnd()']
                    if target.is_windows else ['cat'])
            result = client.pb('exec', target.name, '--timeout', '60s', '--', *argv, input=sent + '\n', timeout=120)
            t.equal(result.code, 0, f'exit code ({result.stderr[-600:]})')
            t.equal(result.stdout.replace('\r\n', '\n').strip(), sent, 'stdin as the target read it')

    client, target = directions[0]
    target.go_offline()
    # the next row of a shared cell needs this machine online (core/group.py); come_online is a no-op when it is already
    t.cleanup(target.come_online, f'bring {target.label} back online after the offline step')
    with t.step(f'offline machine: bounded, actionable error ({client.platform} -> {target.platform})'):
        # The server may still hold the machine Online for a moment after the daemon stops: every attempt must
        # itself end within the bound, and the answer must become the offline one.
        def refused():
            started = time.monotonic()
            result = client.pb('exec', target.name, '--timeout', '60s', '--', *common.posix_or(target, 'echo hi', 'echo hi'),
                               timeout=OFFLINE_BOUND + 30)
            took = time.monotonic() - started
            t.check(took <= OFFLINE_BOUND, f'exec to a stopped machine took {took:.0f}s (bound {OFFLINE_BOUND}s)')
            assert result.code != 0, 'exec still succeeds'
            return result
        try:
            result = t.wait_until(refused, 150, 'exec to fail after the daemon stopped', interval=5)
        finally:
            t.note(f'offline_seconds_exec {target.name}', round(time.monotonic() - target.stopped_at, 1))
        t.equal(result.code, 255, 'exit code of an unreachable machine')
        message = result.stdout + result.stderr
        t.check(re.search(r'(?i)offline|not reachable|unreachable', message),
                f'the error does not say the machine is offline or unreachable: {message[-600:]!r}')
        t.check(target.name in message, f'the error does not name the machine {target.name}: {message[-600:]!r}')
