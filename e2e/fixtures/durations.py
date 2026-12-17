"""How much runner lease a cell asks for, from how long its test really takes.

    need = SETUP_SECONDS + min(timeout, P95_FACTOR x p95 [+ ADDED_SINCE_MEASURED]) + LEASE_MARGIN

p95 is the measured time a PASS cell of this test held runners on this platform (all platforms of the test when this
one has none); without any measurement the test's timeout takes that term's place. The data is durations.json,
written by e2e/tools/measure_durations.py, which states how a cell's duration is measured.
"""
import json
import math
import os
from pathlib import Path

DATA = Path(__file__).with_name('durations.json')
SETUP_SECONDS = 900   # claim, install, sign-up and pairing before the test's own clock matters
LEASE_MARGIN = 600    # on top: evidence, cleanup and a slower day
P95_FACTOR = 1.5
# seconds a test gained that durations.json's runs did not have; drop an entry once the file is measured with it.
# G-25: its second and third rollback.
ADDED_SINCE_MEASURED = {'G-25': 600}


def load(path=DATA):
    return json.loads(Path(path).read_text(encoding='utf-8'))


def measured_p95(data, test_id, platform):
    """Seconds, or None when no PASS cell of the test was measured."""
    found = data['cells'].get(f'{test_id}/{platform}') or data['tests'].get(test_id)
    return found['p95'] if found else None


def lease_capped(need):
    """E2E_LEASE_CAP seconds: the most lease any claim asks for. circlepool hosts live 60 minutes (CircleCI's job limit), so a
    queue on them caps its asks below that and claims hosts in their first minutes; a cell that outlives its host is
    SETUP-FAIL runner_gone (a rerun), never a pass."""
    cap = int(os.environ.get('E2E_LEASE_CAP') or 0)
    return min(need, cap) if cap else need


CIRCLE_LEASE_CAP = 1800  # a circlepool host lives 60 minutes: asked for more, long cells queue forever
CIRCLE_HOST_SECONDS = 3600  # CircleCI's free plan ends a job, and its host, after 60 minutes


def capped_for(name, need):
    """The lease asked of the machine `name`: at most CIRCLE_LEASE_CAP of a circlepool one (E2E_LEASE_CAP overrides)."""
    if name.rpartition('-')[0] != 'circlepool':
        return need
    return min(need, int(os.environ.get('E2E_LEASE_CAP') or CIRCLE_LEASE_CAP))


def lease_need(test, platform, data=None):
    """Seconds of lease a runner must still have when a cell of `test` on `platform` claims it."""
    if getattr(test, 'lease_term', 0):  # a grouped cell holds its runners for all its rows
        return lease_capped(SETUP_SECONDS + test.lease_term + LEASE_MARGIN)
    p95 = measured_p95(load() if data is None else data, test.id, platform)
    term = test.timeout if p95 is None else min(test.timeout, math.ceil(P95_FACTOR * p95)
                                                + ADDED_SINCE_MEASURED.get(test.id, 0))
    return lease_capped(SETUP_SECONDS + term + LEASE_MARGIN)
