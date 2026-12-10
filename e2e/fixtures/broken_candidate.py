"""The deliberately broken update candidates of G-25: the build under test plus one patch to its host child. Everything
else works, so `pb update --from` accepts each as a pb executable and has to notice, by itself, that the new host child
(`pb daemon __host`, paperboatd's child that holds the work socket, hostd and config sync) is no good.

The product has one seam for it: hostruntimecmd.E2EHostChildFault, called at the start of runHostChild before any part
starts, a no-op in every normal build (e2efault_off.go) and the three faults in builds tagged pbe2efault
(e2efault_on.go). The harness builds from source without that tag, so the patch is e2efault_off.go itself: the same
three behaviours, compiled in. paperboatd's own rootupdate judges the candidate (the host child's "ready" line within
its limit, then it stays up), so nothing in this file knows how.

  host-exits        the host child exits with an error at once: the regression case.
  host-exits-late   the host child waits 6 s, then exits with an error (past a first check, inside the stay-up gate).
  host-never-ready  the host child stays alive without ever saying ready (it ends when paperboatd closes the pipe).

build.py copies this file to the builder and runs `python3 -I broken_candidate.py <clone> <commit under test> <name>`:
the patch becomes one local commit on top of that commit, in the builder's throwaway clone, which build_devices.py then
builds like any other revision. It is never pushed; the binaries only go to the controller's cache and from there to
the G-25 device."""
from pathlib import Path
import subprocess
import sys

NAME = 'host-exits'  # the default
VARIANTS = (NAME, 'host-exits-late', 'host-never-ready')
FILE = 'cli/internal/hostruntimecmd/e2efault_off.go'
MARK = 'ROLLBACK-TEST SABOTAGE'
LATE_SECONDS = 6  # past a first readiness check, inside the stay-up gate
IMPORT_ANCHOR = '\t"context"\n\t"io"\n'
FUNC_ANCHOR = 'func E2EHostChildFault(context.Context, io.Reader) error { return nil }\n'
IMPORTS = {NAME: '\t"context"\n\t"errors"\n\t"io"\n',
           'host-exits-late': '\t"context"\n\t"errors"\n\t"io"\n\t"time"\n',
           'host-never-ready': '\t"context"\n\t"errors"\n\t"io"\n'}
FUNCS = {NAME: ('func E2EHostChildFault(context.Context, io.Reader) error {\n'
                f'\treturn errors.New("{MARK}: the host child exits at once")\n'
                '}\n'),
         'host-exits-late': ('func E2EHostChildFault(ctx context.Context, _ io.Reader) error {\n'
                             '\tselect {\n'
                             '\tcase <-ctx.Done():\n'
                             f'\tcase <-time.After({LATE_SECONDS} * time.Second):\n'
                             '\t}\n'
                             f'\treturn errors.New("{MARK}: the host child exits late")\n'
                             '}\n'),
         'host-never-ready': ('func E2EHostChildFault(ctx context.Context, supervisor io.Reader) error {\n'
                              '\tif supervisor != nil {\n'
                              '\t\t_, _ = io.Copy(io.Discard, supervisor)\n'
                              '\t} else {\n'
                              '\t\t<-ctx.Done()\n'
                              '\t}\n'
                              f'\treturn errors.New("{MARK}: the host child never became ready")\n'
                              '}\n')}


def file_of(name):
    if name not in VARIANTS:
        raise ValueError(f'{str(name)[:60]!r} is not a broken candidate: {", ".join(VARIANTS)}')
    return FILE


def edits(name):
    """[(anchor, the anchor patched)] of one variant, all in file_of(name)."""
    file_of(name)
    return [(IMPORT_ANCHOR, IMPORTS[name]), (FUNC_ANCHOR, FUNCS[name])]


def patched(source, name=NAME):
    """file_of(name) with the variant's patch; every patch point must be there exactly once, in unpatched source."""
    changes = edits(name)
    if MARK in source:
        raise ValueError(f'{file_of(name)} is already patched')
    for anchor, _ in changes:
        if source.count(anchor) != 1:
            raise ValueError(f'{file_of(name)}: the patch point {anchor.splitlines()[0].strip()!r} of {name} is there '
                             f'{source.count(anchor)} times (want exactly once): the recipe no longer fits this commit')
    for anchor, new in changes:
        source = source.replace(anchor, new)
    return source


def apply(clone, commit, name=NAME):
    def git(*arguments):
        return subprocess.run(['git', '-C', str(clone), *arguments], check=True, capture_output=True, text=True,
                              timeout=300).stdout.strip()
    file = file_of(name)
    if git('rev-parse', 'HEAD') != commit:
        raise ValueError(f'the clone is not at the commit under test {commit}')
    path = Path(clone) / file
    path.write_bytes(patched(path.read_bytes().decode(), name).encode())
    git('-c', 'user.name=e2e', '-c', 'user.email=e2e@invalid', '-c', 'commit.gpgsign=false', 'commit', '--quiet',
        '--no-verify', '-m', f'{MARK}: {name} (never pushed)', '--', file)
    if git('rev-parse', 'HEAD^') != commit or git('diff', '--name-only', 'HEAD^', 'HEAD') != file:
        raise ValueError('the sabotage commit is not exactly one file on top of the commit under test')
    print(f'sabotage {name} committed on {commit[:12]}')


if __name__ == '__main__':
    apply(sys.argv[1], sys.argv[2], *sys.argv[3:4])
