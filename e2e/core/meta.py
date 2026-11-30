"""How a golden test declares itself, and how the suite is collected.

    @golden('G-12', title='pb exec returns output and exit code',
            platforms=ALL, asserts=['stdout and exit code 7 arrive', ...], timeout=600,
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
IDS = tuple(f'G-{number:02d}' for number in range(1, 32))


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

    def export(self, proofs):
        data = {field.name: getattr(self, field.name) for field in dataclasses.fields(self) if field.name != 'body'}
        data['proof'] = proofs.get(self.id, [])
        return data


def golden(test_id, *, title, platforms, asserts, timeout, needs=(), breaks=None, operator=False):
    """operator=True: the test uses the operator login, so its driver runs on oracle and one at a time."""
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
                           operator, body.__module__, body)
        return body
    return wrap


def collect():
    """{id: Test} of every test module. A duplicate id or a module without exactly one test is an error."""
    tests = {}
    for info in sorted(pkgutil.iter_modules([str(SUITE_DIR)]), key=lambda info: info.name):
        if not re.match(r'g\d\d_', info.name):
            continue
        module = importlib.import_module(f'{SUITE}.{info.name}')
        found = [value.golden for value in vars(module).values()
                 if callable(value) and getattr(value, 'golden', None) and value.golden.module == module.__name__]
        if len(found) != 1:
            raise ValueError(f'{info.name}: exactly one @golden test per module, found {len(found)}')
        test = found[0]
        if not info.name.startswith('g' + test.id[2:] + '_'):
            raise ValueError(f'{info.name}: the module name must start with g{test.id[2:]}_ ({test.id})')
        if test.id in tests:
            raise ValueError(f'{test.id} is declared twice')
        tests[test.id] = test
    return tests


def proofs():
    path = SUITE_DIR / 'proofs.json'
    return json.loads(path.read_text()) if path.is_file() else {}
