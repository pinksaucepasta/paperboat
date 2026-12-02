"""Writes e2e/fixtures/steps.json: what a row's own steps and the shared setup really cost, without queueing.

    python3 -m e2e.tools.measure_steps ~/e2e-runs/confirm/linux ~/e2e-runs/confirm/windows ...

`seconds` of a cell is mostly waiting for runners, sign-in slots and the account's deletion (golden-gaps/TIMINGS.md), none of
which a pre-claimed warm pool and a separate teardown leave on the critical path. So the times come from the transcript's
own markers (`HH:MM:SSZ step:` / `setup:` lines, e2e/core/context.py):

    steps    first test step -> the first cleanup line (pb logs saved before / uninstall / LEFT BEHIND)
    signup   `setup: wait for a sign-in slot` -> the next marker (the slot wait is in it)
    install  `setup: install, pair and bring online X` -> the next setup/step/claim marker, per platform of X
    login    `setup: pb login on ...` -> the next marker

Per (row, platform) the median of the cells that reached their steps (PASS first, else FAIL). SETUP-FAIL cells have no steps.
"""
import json
from pathlib import Path
import re
import statistics
import sys

OUT = Path(__file__).resolve().parents[1] / 'fixtures' / 'steps.json'
STAMP = re.compile(r'^(\d\d):(\d\d):(\d\d)Z (.*)$')
CLAIM = re.compile(r'^setup: claim a fresh (\S+) device for (\S+)$')
INSTALL = re.compile(r'^setup: install, pair and bring online (\S+)$')
MARKER = re.compile(r'(setup|step): |claimed |queued ')
CLEANUP = re.compile(r'pb logs saved before|uninstall --confirmation|LEFT BEHIND|deleting account')


def stamps(text):
    """[(seconds since the first line, text)] of the timestamped lines, across midnight."""
    found, day, last = [], 0, None
    for line in text.splitlines():
        match = STAMP.match(line)
        if not match:
            continue
        seconds = int(match[1]) * 3600 + int(match[2]) * 60 + int(match[3])
        if last is not None and seconds + day < last - 600:
            day += 86400
        last = seconds + day
        found.append((last, match[4]))
    return found


def measure_cell(text, platform):
    """{'steps': s, 'signup': s, 'install': {platform: [s]}, 'login': [s]} of one transcript; steps only if it got there."""
    lines = stamps(text)
    found = {'install': {}, 'login': []}
    steps = [i for i, (_, said) in enumerate(lines) if said.startswith('step: ')]
    if steps:  # to the first cleanup line after the last step: a row's own uninstall is before its last step
        end = next((at for at, said in lines[steps[-1]:] if CLEANUP.search(said)), lines[-1][0])
        found['steps'] = max(end - lines[steps[0]][0], 0)
    roles = {}
    for index, (at, said) in enumerate(lines):
        after = next((later - at for later, text in lines[index + 1:] if MARKER.match(text)), None)
        claim = CLAIM.match(said)
        if claim:
            roles[claim[2]] = claim[1]
        installed = INSTALL.match(said)
        if said == 'setup: wait for a sign-in slot' and after is not None:
            found['signup'] = after
        elif installed and after is not None:
            found['install'].setdefault(roles.get(installed[1], platform), []).append(after)
        elif said.startswith('setup: pb login on') and after is not None:
            found['login'].append(after)
    return found


def collect(roots):
    rows, signup, install, login = {}, [], {}, []
    for root in map(Path, roots):
        for transcript in root.glob('G-*/*/*/transcript.log'):
            result = transcript.with_name('result.json')
            try:
                verdict = json.loads(result.read_text())['verdict']
            except (OSError, ValueError, KeyError):
                continue
            if verdict not in ('PASS', 'FAIL'):
                continue
            test_id, platform = transcript.parts[-4], transcript.parts[-3]
            cell = measure_cell(transcript.read_text(errors='replace'), platform)
            if 'steps' in cell:
                rows.setdefault(f'{test_id}/{platform}', {}).setdefault(verdict, []).append(cell['steps'])
            if verdict == 'PASS':
                signup += [cell['signup']] if 'signup' in cell else []
                login += cell['login']
                for where, seconds in cell['install'].items():
                    install.setdefault(where, []).extend(seconds)
    median = lambda values: round(statistics.median(values), 1)
    best = {key: (found.get('PASS') or found['FAIL']) for key, found in rows.items()}
    return {'source': [str(root) for root in roots],
            'rows': {key: {'steps': median(values), 'n': len(values)} for key, values in sorted(best.items())},
            'signup': median(signup) if signup else 0, 'login': median(login) if login else 0,
            'install': {where: median(values) for where, values in sorted(install.items())}}


if __name__ == '__main__':
    data = collect(sys.argv[1:])
    OUT.write_text(json.dumps(data, indent=1) + '\n')
    print(f'{len(data["rows"])} rows; signup {data["signup"]} s, login {data["login"]} s, install {data["install"]}')
