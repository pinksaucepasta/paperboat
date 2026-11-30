"""Writes e2e/fixtures/durations.json from the PASS cells of a run directory.

    python3 -m e2e.tools.measure_durations ~/e2e-runs/discovery-723bf998

A cell's result.json `seconds` includes waiting for free runners, which says nothing about the lease it needs. The
duration counted is the time the cell held runners, from its transcript:

    held = (end of cell - start of its first claim) - excess claim waiting
    excess of one claim = max(0, ("claimed X" line - "setup: claim ..." line) - CLAIM_ALLOWANCE)

so every claim still counts up to CLAIM_ALLOWANCE (probe, lease check and cleaning a used runner are real time), and
install, sign-up, sign-in slots, the test and cleanup count in full. p95 is nearest-rank (the largest of up to 20
samples), per (test, platform) and per test across platforms.
"""
import argparse
from fnmatch import fnmatch
import json
import math
from pathlib import Path
import re

from e2e.core import verdict as V
from e2e.fixtures import durations

CLAIM_ALLOWANCE = 120
# runs that are not part of the record (SUMMARY.md and launches.txt of discovery-723bf998)
EXCLUDED_RUNS = ('b-*', 'd-*', 'g07-build', 'g07-published', 'aborted-*', 'g25-windows', 'g25b-windows')
EXCLUDED_CELLS = (('a-*', 'G-11'),)  # (run, test): G-11 counts from g11b-*
CLAIM_START = re.compile(r'(\d\d):(\d\d):(\d\d)Z setup: claim (?:a fresh \S+ device for .+|a linux runner for the browser)$')
CLAIMED = re.compile(r'(\d\d):(\d\d):(\d\d)Z claimed \S+ as .+$')


def excluded(run, test_id):
    return (any(fnmatch(run, pattern) for pattern in EXCLUDED_RUNS)
            or any(fnmatch(run, pattern) and test_id == test for pattern, test in EXCLUDED_CELLS))


def claims(transcript, started):
    """[(start, claimed)] of the cell's successful claims, in seconds after `started` (epoch). A browser claim wraps
    no second "claim ..." line; a claim that never succeeded is not listed."""
    found, opened = [], None
    for line in transcript.splitlines():
        start, done = CLAIM_START.match(line), CLAIMED.match(line)
        if not start and not done:
            continue
        hours, minutes, seconds = map(int, (start or done).groups()[:3])
        offset = (hours * 3600 + minutes * 60 + seconds - int(started)) % 86400
        offset = 0 if offset > 86400 - 60 else offset
        if start:
            opened = offset
        elif opened is not None:
            found.append((opened, offset))
            opened = None
    return found


def held_seconds(transcript, started, total):
    """Seconds the cell held runners, claim waiting removed; None when its transcript shows no claim."""
    found = claims(transcript, started)
    if not found:
        return None
    waiting, covered = 0, 0
    for start, done in sorted(found):
        low, high = max(start, covered), done - CLAIM_ALLOWANCE
        if high > low:
            waiting += high - low
            covered = high
    return math.ceil(total - found[0][0] - waiting)


def samples(root):
    """({(test, platform): [(seconds, 'run/test/platform/copy')]}, [PASS cells that could not be measured])"""
    kept, unmeasured = {}, []
    for path in sorted(Path(root).glob('*/*/*/*/result.json')):
        run, test_id, platform, copy = path.parts[-5:-1]
        if excluded(run, test_id):
            continue
        try:
            record = json.loads(path.read_text(encoding='utf-8'))
            if record['verdict'] != V.PASS or record.get('sabotage'):
                continue
            held = held_seconds((path.parent / 'transcript.log').read_text(encoding='utf-8', errors='replace'),
                                record['started'], record['seconds'])
        except (OSError, ValueError, KeyError):
            held = None
        cell = f'{run}/{test_id}/{platform}/{copy}'
        if held is None:
            unmeasured.append(cell)
        else:
            kept.setdefault((test_id, platform), []).append((held, cell))
    return kept, unmeasured


def p95(values):
    return sorted(values)[math.ceil(0.95 * len(values)) - 1]


def summary(values):
    return {'p95': p95(values), 'n': len(values), 'min': min(values)}


def table(kept, source):
    tests = {}
    for (test_id, _), found in kept.items():
        tests.setdefault(test_id, []).extend(seconds for seconds, _ in found)
    return {'source': source,
            'measure': f'seconds a PASS cell held runners, each claim counted up to {CLAIM_ALLOWANCE}s; nearest-rank p95',
            'cells': {f'{test_id}/{platform}': summary([seconds for seconds, _ in found])
                      for (test_id, platform), found in sorted(kept.items())},
            'tests': {test_id: summary(values) for test_id, values in sorted(tests.items())}}


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument('root', type=Path)
    parser.add_argument('-o', '--output', type=Path, default=durations.DATA)
    options = parser.parse_args(argv)
    kept, unmeasured = samples(options.root)
    if not kept:
        raise SystemExit(f'no measurable PASS cell under {options.root}')
    data = table(kept, options.root.resolve().name)
    options.output.write_text(json.dumps(data, indent=1) + '\n', encoding='utf-8')
    print(f'{sum(len(found) for found in kept.values())} PASS cells, {len(data["cells"])} (test, platform), '
          f'{len(data["tests"])} tests -> {options.output}')
    for cell in unmeasured:
        print(f'not measured: {cell}')


if __name__ == '__main__':
    main()
