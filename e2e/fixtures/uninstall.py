"""Every row's cleanup checks `pb uninstall`: on a machine that had pb installed, the user's own command with its
confirmation must exit 0 and leave nothing behind (the platform's leftovers check). A failure is the product's, on that
row.

It runs first of everything a release does, on the state the test left: nothing is brought back online, stopped,
removed or purged before it. Only after `pb uninstall` returned are the harness's own pb sessions ended (as a user
closes their terminals) and the leftovers read; every later command on the way only reads, and the purge comes after
the verdict, in Device.cleanup().

Nothing is judged where the product had no fair chance: a SETUP-FAIL cell, a sabotage run, pb never fully installed
or removed by the row itself, or a machine that does not answer, whose lease is over or that cannot be inspected."""
import time

from e2e.core import verdict as V
from e2e.platforms import guard

STEP = 'cleanup: pb uninstall leaves nothing behind'
SSH_FAILED = 255  # the transport's own exit code: nothing was learned about pb


def unfair(t, device, watch):
    """Why this machine's uninstall cannot be held against pb, or None."""
    if t.record is None or t.record['verdict'] == V.SETUP_FAIL:
        return 'the cell is SETUP-FAIL'
    if t.record['sabotage']:
        return 'a sabotage run: its state is not one a user makes'
    if watch.lease_end is not None and time.time() >= watch.lease_end:
        return 'the runner\'s lease is over'
    try:
        if not device.answers():
            return 'the machine does not answer'
    except Exception as problem:
        return f'the machine cannot be asked: {type(problem).__name__}: {problem}'[:400]
    return None


def check(t, device, watch):
    """Run and judge `pb uninstall` on `device`; a failure goes to t.cleanup_failure(). Never raises an Exception:
    whatever stops the check from judging is noted, and the cell's cleanup goes on."""
    if not device.pb_installs:
        return
    note = f'uninstall_not_checked_{device.label}'
    why = unfair(t, device, watch)
    if why:
        t.note(note, why)
        return
    try:
        guard.require_wipeable(device.host)
        open_sessions = device.open_sessions()
        results = device.uninstall_installs()
        said, unjudged = device.uninstall_note, device.uninstall_unjudged
        if said:
            t.note(f'uninstall_finished_{device.label}', said)
        device.forget_offline()  # there is nothing left to bring back
        for problem in device._kill_procs():
            t.log(f'{device.label}: ending the harness\'s sessions: {problem}')
        remaining = device.remaining_after_uninstall(open_sessions)
    except Exception as problem:
        t.note(note, f'the check could not run: {type(problem).__name__}: {problem}'[:600])
        return
    failed = [(who, result) for who, result in results if result.code != 0]
    if not failed and not remaining:
        t.note(f'uninstall_checked_{device.label}', 'clean')
        return
    if any(result.code == SSH_FAILED for _, result in failed):
        why = 'ssh failed during pb uninstall (exit 255)'
    why = why or unjudged or unfair(t, device, watch)  # a machine gone during the uninstall says nothing about pb
    if why:
        t.note(note, why)
        return
    listing = read_listing(device, remaining)
    problems = [f'pb uninstall{who} exited {result.code}: {result.output[-600:]}' for who, result in failed]
    if remaining:
        problems.append(f'left behind: {remaining}')
        problems.append(f'entries: {entries(listing)}')
    if said:
        problems.append(said)
    if open_sessions:
        problems.insert(0, f'({open_sessions} pb session(s) of the test were still open when it ran)')
    keep_evidence(t, device, results, remaining, listing)
    t.cleanup_failure(STEP, f'{device.label}: ' + '; '.join(problems))


def read_listing(device, remaining):
    """The names under the leftover directories, read before the purge. No file's content is read."""
    try:
        return device.listing(remaining)
    except Exception as problem:
        return f'could not be listed: {type(problem).__name__}: {problem}'


def entries(listing):
    """The listing on one line, for the failure itself: what the product did not remove."""
    return ', '.join(line.strip() for line in listing.splitlines() if line.strip() and not line.startswith('== '))


def keep_evidence(t, device, results, remaining, listing):
    """What uninstall said and what stayed."""
    parts = [f'pb uninstall{who}: exit {result.code}\n{result.output[-20000:]}' for who, result in results]
    parts.append('left behind:\n' + '\n'.join(remaining))
    parts.append('entries:\n' + listing[:200_000])
    try:
        directory = t.dir / 'evidence'
        directory.mkdir(exist_ok=True)
        (directory / f'uninstall-{device.label.replace(":", "-")}.log').write_text(t.redact('\n\n'.join(parts)),
                                                                                  encoding='utf-8')
    except OSError as problem:
        t.log(f'could not keep the uninstall evidence: {problem}')
