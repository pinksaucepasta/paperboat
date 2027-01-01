"""The machines a run may use: one line each in the file E2E_MACHINES names (default e2e/machines.tsv):

    name ssh-alias linux|macos|windows [reboot]

Spaces or tabs, # starts a comment. `reboot` marks a machine that comes back after a reboot. Nothing outside this list is
claimed, and platforms/guard.py refuses to wipe anything else.
"""
import os
from pathlib import Path
import re
from typing import NamedTuple

from e2e.core import platforms as P, verdict as V

DEFAULT = Path(__file__).resolve().parents[1] / 'machines.tsv'
NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,62}')
ALIAS = re.compile(r'(?:[A-Za-z0-9_][A-Za-z0-9._-]{0,62}@)?[A-Za-z0-9][A-Za-z0-9._-]{0,252}')
REBOOT = 'reboot'


class Machine(NamedTuple):
    name: str
    alias: str
    platform: str
    reboot: bool


def path():
    return Path(os.environ.get('E2E_MACHINES') or DEFAULT).expanduser()


def read():
    """{name: Machine} in file order. A line that cannot be read is a SetupError naming its number, so a typo never
    silently drops a machine. One name and one alias per machine: two lines for one machine would let two cells share it."""
    try:
        text = path().read_text(encoding='utf-8')
    except FileNotFoundError:
        raise V.SetupError(f'no machine list at {path()}: copy e2e/machines.example.tsv there (or set E2E_MACHINES)') from None
    except (OSError, UnicodeDecodeError) as problem:
        raise V.SetupError(f'cannot read the machine list {path()}: {type(problem).__name__}') from None
    found, aliases = {}, set()
    for number, line in enumerate(text.splitlines(), 1):
        fields = line.split('#', 1)[0].split()
        if not fields:
            continue
        if (len(fields) not in (3, 4) or not NAME.fullmatch(fields[0]) or not ALIAS.fullmatch(fields[1])
                or fields[2] not in P.HOSTS or fields[3:] not in ([], [REBOOT])
                or fields[0] in found or fields[1] in aliases):
            raise V.SetupError(f'{path()} line {number}: want `name ssh-alias linux|macos|windows [reboot]` with a name '
                               'and an alias used once')
        found[fields[0]] = Machine(*fields[:3], len(fields) == 4)
        aliases.add(fields[1])
    return found
