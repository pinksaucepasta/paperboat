"""Every row's cleanup checks `pb uninstall`: on a machine that had pb installed, the user's own command with its
confirmation must exit 0 and leave nothing behind (the platform's leftovers check), and treat the Paperboat Inbox as
uninstall_inbox.py says: gone when it holds no user file, else kept unchanged and named. A failure is the product's, on
that row.

It runs first of everything a release does, on the state the test left: nothing is brought back online, stopped,
removed or purged before it. Only after `pb uninstall` returned are the harness's own pb sessions ended (as a user
closes their terminals) and the leftovers read: on Linux and macOS 30 s after it returned, on Windows once its helper
has finished (platforms/windows.py). Every command on the way only reads, and the purge comes after the verdict, in
Device.cleanup().

No fault of pb where it had no fair chance: a SETUP-FAIL cell, a sabotage run, pb never fully installed or removed by
the row itself are not checked. Where the check cannot be made (a machine that does not answer or whose lease is over,
ssh failing, a machine that cannot be inspected) nothing is held against pb, and a cell that had passed is SETUP-FAIL:
it never passes unchecked."""
import time

from e2e.core import verdict as V
from e2e.fixtures import uninstall_inbox
from e2e.platforms import guard

STEP = 'cleanup: pb uninstall leaves nothing behind'
SSH_FAILED = 255  # the transport's own exit code: nothing was learned about pb


def not_wanted(t):
    """Why this cell's uninstall is not checked at all, or None."""
    if t.record is None or (t.record['verdict'] == V.SETUP_FAIL and not t.record.get('unverified')):
        return 'the cell is SETUP-FAIL'
    if t.record['sabotage']:
        return 'a sabotage run: its state is not one a user makes'
    return None


def gone(device, watch):
    """Why this machine cannot show anything about pb any more, or None."""
    if watch.lease_end is not None and time.time() >= watch.lease_end:
        return 'the runner\'s lease is over'
    try:
        if not device.answers():
            return 'the machine does not answer'
    except Exception as problem:
        return f'the machine cannot be asked: {type(problem).__name__}: {problem}'[:400]
    return None


def unverified(t, device, why):
    t.note(f'uninstall_not_checked_{device.label}', why)
    t.cleanup_unverified(STEP, f'{device.label}: {why}')


def save_runtime_state(t, device):
    """What uninstall removes that explains a failure later (renewal records, the services' own logs). Never the reason
    a cell fails."""
    try:
        directory = t.dir / 'before-uninstall'
        directory.mkdir(exist_ok=True)
        said = device.before_uninstall(directory)
        t.scrub(directory)
        if isinstance(said, str) and said.strip():
            t.note(f'renewal_state_before_uninstall_{device.label}', said.strip()[:900])
    except Exception as problem:
        t.log(f'{device.label}: the state before uninstall was not saved: {type(problem).__name__}: {problem}')


def check(t, device, watch):
    """Run and judge `pb uninstall` on `device`: a failure goes to t.cleanup_failure(), a check that cannot be made to
    t.cleanup_unverified(). Never raises an Exception: the cell's cleanup goes on."""
    if not device.pb_installs:
        return
    why = not_wanted(t)
    if why:
        t.note(f'uninstall_not_checked_{device.label}', why)
        return
    why = gone(device, watch)
    if why:
        unverified(t, device, why)
        return
    try:
        guard.require_wipeable(device.host)
        save_runtime_state(t, device)
        inbox_before, unread = read_inbox(device)
        open_sessions = device.open_sessions()
        results = device.uninstall_installs()
        said, status = device.uninstall_note, device.uninstall_status
        if said:
            t.note(f'uninstall_finished_{device.label}', said)
        device.forget_offline()  # there is nothing left to bring back
        for problem in device._kill_procs():
            t.log(f'{device.label}: ending the harness\'s sessions: {problem}')
        remaining = device.remaining_after_uninstall(open_sessions)
        inbox_after, unread_after = read_inbox(device)
    except Exception as problem:
        unverified(t, device, f'the check could not run: {type(problem).__name__}: {problem}'[:600])
        return
    unread = unread or unread_after
    kept = uninstall_inbox.said_kept([result.output for _, result in results] + [status or ''])
    inbox_wrong = []
    if not unread:
        keep(t, f'inbox-{device.label}.log', uninstall_inbox.report(inbox_before, inbox_after, kept))
        inbox_wrong = uninstall_inbox.judge(inbox_before, inbox_after, kept)
    failed = [(who, result) for who, result in results if result.code != 0]
    if not failed and not remaining and not inbox_wrong:
        if unread:
            unverified(t, device, unread)
        else:
            t.note(f'uninstall_checked_{device.label}', 'clean')
        return
    if any(result.code == SSH_FAILED for _, result in failed):
        why = 'ssh failed during pb uninstall (exit 255)'
    why = why or gone(device, watch)  # a machine that went away during the uninstall says nothing about pb
    if why:
        unverified(t, device, why)
        return
    listing = read_listing(device, remaining)
    problems = [f'pb uninstall{who} exited {result.code}: {result.output[-600:]}' for who, result in failed]
    if remaining:
        problems.append(f'left behind: {remaining}')
        problems.append(f'entries: {entries(listing)}')
    problems += inbox_wrong
    if said:
        problems.insert(0, said)
    if status:
        keep_status(t, device, status)
        problems.append(f'status.json: {status[:600]}')
    if open_sessions:
        problems.insert(0, f'({open_sessions} pb session(s) of the test were still open when it ran)')
    keep_evidence(t, device, results, remaining, listing)
    t.cleanup_failure(STEP, f'{device.label}: ' + '; '.join(problems))


def read_inbox(device, home=None):
    """-> (snapshot, None), or ({}, why it could not be read): `pb uninstall` is judged on the rest all the same."""
    try:
        return uninstall_inbox.read(device, home=home), None
    except Exception as problem:
        return {}, f'the Inbox could not be read: {type(problem).__name__}: {problem}'[:600]


def keep(t, name, text):
    """One redacted evidence file."""
    try:
        directory = t.dir / 'evidence'
        directory.mkdir(exist_ok=True)
        (directory / name.replace(':', '-')).write_text(t.redact(text), encoding='utf-8')
    except OSError as problem:
        t.log(f'could not keep the uninstall evidence {name}: {problem}')


def keep_status(t, device, status):
    """The product's own status file, with the result and in the evidence; redacted as everything is."""
    t.note(f'uninstall_status_{device.label}', status[:4000])
    keep(t, f'uninstall-{device.label}-status.json', status + '\n')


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
    keep(t, f'uninstall-{device.label}.log', '\n\n'.join(parts))
