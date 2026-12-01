"""pb's logs of every machine, saved into the cell's evidence before anything removes them.

`pb uninstall`, the harness's purge and `docker rm` delete what explains a failure later: the services' logs (hostd's
among them), the local diagnostic events (the only place the product records a failed identity renewal) and the renewal
records, and what a failing machine wrote last matters most: those are read immediately before each
removal, newest first. So whoever removes pb - the cell's uninstall check, a row's own step, the cleanup of a finished lane's
leftovers, cleanup itself - the driver calls save() first (platforms/base.py), whatever the verdict. What each platform
reads is platforms/pblogs.py.

evidence/before-removal/<nn>-<machine>/<stream>.log, redacted before it is written. A read that fails, times out or has
no time left says NOT COLLECTED in its file and in the result's notes; one that leaves something out says CUT SHORT in
both. It is never the reason a cell fails, and the removal goes on."""
import re
import time

from e2e.platforms.base import LIMIT

BUDGET = 240  # seconds one save may take in all
EACH = 90     # and one read of it
# read last, as close to the removal as can be, and never starved by what comes first (journals outlive pb; these do
# not): the other reads leave RESERVE of the budget, and each of these gets FLOOR seconds even when it is gone
LATE = ('diagnostics', 'renewal-lines', 'renewal-state')
RESERVE, FLOOR = 60, 20
NOT_COLLECTED = re.compile(r'(?m)^NOT COLLECTED: (.*)$')
CUT = re.compile(r'(?m)^(?:CUT SHORT|== .*\(CUT SHORT)')


def needed(device):
    """Is there anything of pb whose logs are about to go? Not knowing counts as yes."""
    if device.pb_installs:
        return True
    try:
        return device.has_pb_state()
    except Exception:
        return True


def save(t, device, what, force=False):
    """Save `device`'s pb logs before `what` removes them. Never raises an Exception: the removal goes on."""
    _guarded(t, device, f'before {what}', lambda: force or needed(device))


def save_after(t, device):
    """What the removals left of the logs, read once more when they are over: a journal (and `docker logs`) outlives pb
    and holds the lines written while it was uninstalled; a log file that went with pb says it is not there. Only on a
    machine whose logs were saved before a removal, and while it is still held. Never raises an Exception."""
    _guarded(t, device, 'after the last removal',
             lambda: getattr(device, 'logs_saved', False) is True and device.logs_survive(), '-after-removal')


def _guarded(t, device, when, wanted, tail=''):
    # old log lines name old support references: they are evidence, not references this cell's own commands printed
    refs = getattr(t, 'support_refs', None)
    printed = len(refs) if isinstance(refs, list) else None
    try:
        if wanted():
            _save(t, device, when, tail)
    except Exception as problem:
        _missed(t, device, when, f'{type(problem).__name__}: {problem}')
    finally:
        if printed is not None:
            del refs[printed:]


def _missed(t, device, when, why):
    try:
        t.note(f'removal_logs_not_collected_{device.label}', f'{when}: {why}'[:900])
        t.log(f'{device.label}: pb logs NOT COLLECTED {when}: {why}')
    except Exception:
        pass


def _save(t, device, when, tail):
    device.logs_saved = True
    root = t.dir / 'evidence' / 'before-removal'
    root.mkdir(parents=True, exist_ok=True)
    number = len(list(root.iterdir())) + 1
    directory = root / f'{number:02d}-{re.sub(r"[^A-Za-z0-9._-]+", "-", device.label)}{tail}'
    directory.mkdir()
    header = f'saved {when}, {time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}\n'
    try:
        why = '' if device.logs_reachable() else 'the machine does not answer'
    except Exception as problem:
        why = f'the machine cannot be asked: {type(problem).__name__}: {problem}'
    streams = {} if why else device.removal_streams(t.started)
    if not streams:
        why = why or 'there is no log reader for this platform'
        (directory / 'nothing.log').write_text(t.redact(f'{header}NOT COLLECTED: {why}\n'), encoding='utf-8')
    missed, cut = [why] if why else [], []
    deadline = time.monotonic() + BUDGET
    for name, stream in sorted(streams.items(), key=lambda item: item[0] in LATE):
        left = deadline - time.monotonic()
        seconds = int(max(FLOOR, min(EACH, left)) if name in LATE else min(EACH, left - RESERVE))
        if seconds < 5:
            text, failed = '', f'the {BUDGET} s for these logs were used up'
        else:
            try:
                text, failed = stream(seconds)
            except Exception as problem:
                text, failed = '', f'{type(problem).__name__}: {problem}'[:600]
        if len(text.encode('utf-8', 'replace')) > LIMIT:
            # from a line's start: half a line could be half a secret, which the redactor would not recognise
            text = text[-LIMIT:].partition('\n')[2]
            text = f'CUT SHORT: only the last {LIMIT} characters are here; the beginning is missing\n{text}'
        if failed:
            text += f'\nNOT COLLECTED: {failed}\n'
        body = t.redact(header + text)
        (directory / f'{name}.log').write_text(body, encoding='utf-8', errors='replace')
        missed += [f'{name}: {line}' for line in NOT_COLLECTED.findall(body)]
        if CUT.search(body):
            cut.append(name)
        if name == 'renewal-state':
            t.note(f'renewal_state_before_removal_{number:02d}_{device.label}', body.partition('\n')[2].strip()[:900])
    where = f'evidence/before-removal/{directory.name}'
    t.log(f'{device.label}: pb logs saved {when} in {where}')
    if missed:
        t.note(f'removal_logs_not_collected_{number:02d}_{device.label}',
               f'{when} ({where}): ' + '; '.join(missed)[:900])
    if cut:
        t.note(f'removal_logs_cut_short_{number:02d}_{device.label}',
               f'{when} ({where}): {", ".join(cut)} (each file says what is missing)')
