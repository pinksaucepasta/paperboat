"""The deliberately broken update candidates of G-25: the build under test plus one patch to its hostd. Everything else
works, so `pb update --from` accepts each as a pb executable and has to notice, by itself, that the new hostd is no good.
Every platform's hostd service (`pb daemon __runtime-hostd`; Windows: `pb __runtime-hostd`) enters execute() with
args[0] == "hostd"; `pb --version`, which the update asks the candidate, does not.

The readiness check that judges a candidate is the INSTALLED pb's, never the candidate's. Before the update gate
(e72d86a255) it is: one `GET /healthz` answered 200 {"live":true}, which the previous hostd can still answer during the
handover (Linux, macOS), or one worker heartbeat (Windows). The gate (8b614f54c) wants the new hostd to stay up 12 s
and to answer with the candidate's own version in X-Paperboat-Version.

  hostd-exits        hostd exits with status 1 at once: the regression case. The pre-gate Linux check refused it too.
  hostd-exits-late   hostd runs as it should, then exits with status 1 six seconds after it started.
  hostd-old-version  hostd stays up, and /healthz names the version of the build under test, not the candidate's.

build.py copies this file to the builder and runs `python3 -I broken_candidate.py <clone> <commit under test> <name>`:
the patch becomes one local commit on top of that commit, in the builder's throwaway clone, which build_devices.py then
builds like any other revision. It is never pushed; the binaries only go to the controller's cache and from there to
the G-25 device."""
from pathlib import Path
import re
import subprocess
import sys

NAME = 'hostd-exits'  # the default
VARIANTS = (NAME, 'hostd-exits-late', 'hostd-old-version')
FILE = 'cli/internal/hostruntimecmd/main.go'
HEALTH_FILE = 'cli/internal/hostruntime/runtime/host_diagnostics.go'
MARK = 'ROLLBACK-TEST SABOTAGE'
ANCHOR = ('func execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {\n')
PATCH = ('\tif len(args) > 0 && args[0] == "hostd" { // ROLLBACK-TEST SABOTAGE (never committed to the product)\n'
         '\t\treturn 1\n'
         '\t}\n')
LATE_SECONDS = 6  # past the pre-gate check, inside the gate's 12 s
LATE_ANCHOR = '\tif args[0] == "hostd" {\n'
LATE_PATCH = ('\t\tgo func() { // ROLLBACK-TEST SABOTAGE (never committed to the product)\n'
              f'\t\t\ttime.Sleep({LATE_SECONDS} * time.Second)\n'
              '\t\t\tos.Exit(1)\n'
              '\t\t}()\n')
IMPORT_ANCHOR = '\t"os"\n'  # one line only: its neighbours in the import block change with the product
IMPORT_PATCH = '\t"time"\n'
HEALTH_ANCHOR = '\t_, _ = io.WriteString(writer, `{"live":true}`)\n'


def file_of(name):
    if name not in VARIANTS:
        raise ValueError(f'{str(name)[:60]!r} is not a broken candidate: {", ".join(VARIANTS)}')
    return HEALTH_FILE if name == 'hostd-old-version' else FILE


def edits(name, old_version):
    """[(anchor, the anchor patched)] of one variant, all in file_of(name)."""
    file_of(name)
    if name == NAME:
        return [(ANCHOR, ANCHOR + PATCH)]
    if name == 'hostd-exits-late':
        return [(IMPORT_ANCHOR, IMPORT_ANCHOR + IMPORT_PATCH), (LATE_ANCHOR, LATE_ANCHOR + LATE_PATCH)]
    if not re.fullmatch(r'dev-[0-9a-f]{7,40}|\d{4}\.\d{2}\.\d{2}\.\d+', old_version):
        raise ValueError(f'{name} needs the version of the build under test, got {old_version[:60]!r}')
    # Set replaces whatever the handler set before, so this holds with and without the gate's own header line;
    # it goes right before the body, after which no header can be changed
    return [(HEALTH_ANCHOR, f'\twriter.Header().Set("X-Paperboat-Version", "{old_version}") // {MARK}\n' + HEALTH_ANCHOR)]


def patched(source, name=NAME, old_version=''):
    """file_of(name) with the variant's patch; every patch point must be there exactly once, in unpatched source."""
    changes = edits(name, old_version)
    if MARK in source:
        raise ValueError(f'{file_of(name)} is already patched')
    if name == 'hostd-exits-late' and IMPORT_PATCH in source:
        raise ValueError(f'{FILE} already imports time: the recipe no longer fits this commit')
    for anchor, _ in changes:
        if source.count(anchor) != 1:
            raise ValueError(f'{file_of(name)}: the patch point {anchor.splitlines()[0].strip()!r} of {name} is there '
                             f'{source.count(anchor)} times (want exactly once): the recipe no longer fits this commit')
    for anchor, new in changes:
        source = source.replace(anchor, new)
    return source


def apply(clone, commit, name=NAME, old_version=''):
    def git(*arguments):
        return subprocess.run(['git', '-C', str(clone), *arguments], check=True, capture_output=True, text=True,
                              timeout=300).stdout.strip()
    file = file_of(name)
    if git('rev-parse', 'HEAD') != commit:
        raise ValueError(f'the clone is not at the commit under test {commit}')
    # the version of the build under test: a release's tag, else what build_devices.py names this commit's own build
    old_version = old_version or 'dev-' + git('rev-parse', '--short', commit)
    path = Path(clone) / file
    path.write_bytes(patched(path.read_bytes().decode(), name, old_version).encode())
    git('-c', 'user.name=e2e', '-c', 'user.email=e2e@invalid', '-c', 'commit.gpgsign=false', 'commit', '--quiet',
        '--no-verify', '-m', f'{MARK}: {name} (never pushed)', '--', file)
    if git('rev-parse', 'HEAD^') != commit or git('diff', '--name-only', 'HEAD^', 'HEAD') != file:
        raise ValueError('the sabotage commit is not exactly one file on top of the commit under test')
    print(f'sabotage {name} committed on {commit[:12]}')


if __name__ == '__main__':
    apply(sys.argv[1], sys.argv[2], *sys.argv[3:5])
