"""How a golden test declares itself, and how the suite is collected.

    @golden('G-12', title='pb exec returns output and exit code',
            platforms=P.HOSTS, asserts=['stdout and exit code 7 arrive', ...], timeout=600,
            needs=['account', 'devices:2'], breaks={'daemon-stopped': 'the target daemon is stopped first'})
    def run(t): ...

One module under e2e/suites/golden/ holds exactly one test. `breaks` names the sabotage switches the body honours
through t.broken(name): with the switch on, the asserted product condition is broken and the cell must say FAIL.
`proof` records the runs that showed it, from e2e/suites/golden/proofs.json.
"""
import dataclasses
import importlib
import json
from pathlib import Path
import pkgutil
import re

from e2e.core import platforms as P

SUITE = 'e2e.suites.golden'
SUITE_DIR = Path(__file__).resolve().parents[1] / 'suites' / 'golden'
IDS = tuple(f'G-{number:02d}' for number in (*range(1, 38), 39, 40, 42, 44, 45, 46, 47, 48, 51, 52, 54, 57, 58, 59, 60, 61, 62, 63, 64))


@dataclasses.dataclass(frozen=True)
class Test:
    id: str
    title: str
    platforms: tuple
    asserts: tuple
    timeout: int
    needs: tuple
    breaks: dict
    operator: bool
    module: str
    body: object = dataclasses.field(compare=False, repr=False)
    proof_pending: str = ''  # why no run has proved the row can fail yet; such a row has no entry in proofs.json
    server_logs_always: bool = False  # the server's logs through the end of cleanup, whatever the verdict
    lease_term: int = 0  # a grouped cell: the whole lease it asks of each runner (group.group_lease); 0 = by timeout/p95

    def export(self, proofs):
        data = {field.name: getattr(self, field.name) for field in dataclasses.fields(self) if field.name != 'body'}
        data['proof'] = proofs.get(self.id, [])
        return data


def golden(test_id, *, title, platforms, asserts, timeout, needs=(), breaks=None, operator=False, proof_pending='',
           server_logs_always=False):
    """operator=True: the test uses the operator login, so its driver runs on the controller and one at a time.
    proof_pending: the row's sabotage switches have not been shown to fail on a live run yet, and why. It is listed as
    pending, never as proven, and the mark is removed with the first recorded proof.
    server_logs_always=True: every cell, whatever its verdict, keeps the server, edge and relay logs from its start to
    after its last cleanup (evidence/through-uninstall/)."""
    if test_id not in IDS:
        raise ValueError(f'{test_id} is not a golden id')
    if not platforms or any(platform not in P.KNOWN for platform in platforms):
        raise ValueError(f'{test_id}: unknown platforms {platforms}')
    if not asserts or not title:
        raise ValueError(f'{test_id}: title and asserts are required')
    if not 30 <= timeout <= 3600:
        raise ValueError(f'{test_id}: timeout {timeout}s is outside 30..3600')
    if not breaks:
        raise ValueError(f'{test_id}: declare at least one sabotage switch, so the test can be shown to fail')

    def wrap(body):
        body.golden = Test(test_id, title, tuple(platforms), tuple(asserts), int(timeout), tuple(needs), dict(breaks),
                           operator, body.__module__, body, proof_pending, server_logs_always)
        return body
    return wrap


def modules():
    """{id: module name} of every test module, from the file names alone."""
    found = {}
    for info in sorted(pkgutil.iter_modules([str(SUITE_DIR)]), key=lambda info: info.name):
        matched = re.match(r'g(\d\d)_', info.name)
        if not matched:
            continue
        test_id = f'G-{matched[1]}'
        if test_id in found:
            raise ValueError(f'{test_id} has two modules: {found[test_id]} and {info.name}')
        found[test_id] = info.name
    return found


def load(test_id, name=None):
    """One test, importing only its own module: a cell must not fail because another row's file is broken."""
    name = name or modules().get(test_id)
    if not name:
        raise ValueError(f'no module for {test_id}')
    module = importlib.import_module(f'{SUITE}.{name}')
    found = [value.golden for value in vars(module).values()
             if callable(value) and getattr(value, 'golden', None) and value.golden.module == module.__name__]
    if len(found) != 1:
        raise ValueError(f'{name}: exactly one @golden test per module, found {len(found)}')
    if found[0].id != test_id:
        raise ValueError(f'{name}: the module name says {test_id}, the test says {found[0].id}')
    return found[0]


def collect():
    """{id: Test} of every test module."""
    return {test_id: load(test_id, name) for test_id, name in modules().items()}


def proofs():
    path = SUITE_DIR / 'proofs.json'
    return json.loads(path.read_text()) if path.is_file() else {}
