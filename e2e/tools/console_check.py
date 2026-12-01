"""Is the served console verified for a build? The cells' own gate, with no cell.

    python3 -m e2e.tools.console_check <build-sha>        (or: python3 e2e/tools/console_check.py <build-sha>)

Prints the build, the commit the served console says it was built from, and VERIFIED or NOT VERIFIED with the reason.
Exit 0 only when verified; 1 when the console is stale, unknown, unreadable or cannot be compared with the build; 2 when
the argument does not name a commit of this repository. E2E_CONSOLE_SKEW has no effect here.
"""
import argparse
from pathlib import Path
import re
import sys

if not __package__:  # run by its path
    sys.path.insert(0, str(Path(__file__).resolve().parents[2]))

from e2e.core import verdict as V
from e2e.fixtures import browser, build


class Notes:
    """What the gate records about a cell, kept to be printed."""

    def __init__(self):
        self.notes = {}

    def note(self, key, value):
        self.notes[key] = value


def commit_of(name):
    """The full commit `name` (a commit SHA, short or full) stands for, fetching origin/main when it is not here."""
    if not re.fullmatch(r'[0-9a-f]{7,40}', name):
        raise V.SetupError(f'{name[:60]!r} is not a commit SHA (7 to 40 lowercase hex digits)')
    for attempt in range(2):
        if attempt:
            build.git('fetch', '--quiet', 'origin', 'main', check=False)
        found = build.git('rev-parse', '--verify', '--quiet', f'{name}^{{commit}}', check=False)
        if found.returncode == 0:
            return found.stdout.strip()
    raise V.SetupError(f'this repository has no single commit {name}, after a fetch of origin/main')


def main(argv=None):
    parser = argparse.ArgumentParser(prog='python3 -m e2e.tools.console_check',
                                     description='Is the served console verified for this build?')
    parser.add_argument('build_sha', help='the commit of the build under test')
    arguments = parser.parse_args(argv)
    try:
        built = commit_of(arguments.build_sha)
    except V.SetupError as problem:
        print(f'NOT VERIFIED: {problem}')
        return 2
    seen = Notes()
    try:
        browser.require_fresh_console(seen, built)
        verdict, code = 'VERIFIED', 0
    except V.SetupError as problem:
        verdict, code = f'NOT VERIFIED: {problem}', 1
    print(f'build under test: {built}')
    print(f'served console:   {seen.notes.get("console_sha", "unknown")}')
    print(verdict)
    return code


if __name__ == '__main__':
    sys.exit(main())
