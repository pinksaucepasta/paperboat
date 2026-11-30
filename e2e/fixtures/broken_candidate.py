"""The deliberately broken update candidate of G-25: the build under test whose hostd exits at once with status 1.
Everything else works, so `pb update --from` accepts it as a pb executable and has to notice, by itself, that the new
hostd never serves. Same recipe as the live check of the update rollback fix: every platform's hostd service
(`pb daemon __runtime-hostd`; Windows: `pb __runtime-hostd`) enters execute() with args[0] == "hostd".

build.py copies this file to the builder and runs `python3 -I broken_candidate.py <clone> <commit under test>`: the
patch becomes one local commit on top of that commit, in the builder's throwaway clone, which build_devices.py then
builds like any other revision. It is never pushed; the binaries only go to the controller's cache and from there to
the G-25 device."""
from pathlib import Path
import subprocess
import sys

NAME = 'hostd-exits'
FILE = 'cli/internal/hostruntimecmd/main.go'
ANCHOR = ('func execute(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {\n')
PATCH = ('\tif len(args) > 0 && args[0] == "hostd" { // ROLLBACK-TEST SABOTAGE (never committed to the product)\n'
         '\t\treturn 1\n'
         '\t}\n')


def patched(source):
    """main.go with the sabotage as execute's first statement; the anchor must be there exactly once."""
    if source.count(ANCHOR) != 1 or PATCH in source:
        raise ValueError(f'{FILE}: the function the sabotage goes into is there {source.count(ANCHOR)} times '
                         '(want exactly once, unpatched): the recipe no longer fits this commit')
    return source.replace(ANCHOR, ANCHOR + PATCH)


def apply(clone, commit):
    def git(*arguments):
        return subprocess.run(['git', '-C', str(clone), *arguments], check=True, capture_output=True, text=True,
                              timeout=300).stdout.strip()
    if git('rev-parse', 'HEAD') != commit:
        raise ValueError(f'the clone is not at the commit under test {commit}')
    path = Path(clone) / FILE
    path.write_bytes(patched(path.read_bytes().decode()).encode())
    git('-c', 'user.name=e2e', '-c', 'user.email=e2e@invalid', '-c', 'commit.gpgsign=false', 'commit', '--quiet',
        '--no-verify', '-m', 'ROLLBACK-TEST SABOTAGE: hostd exits at once (never pushed)', '--', FILE)
    if git('rev-parse', 'HEAD^') != commit or git('diff', '--name-only', 'HEAD^', 'HEAD') != FILE:
        raise ValueError('the sabotage commit is not exactly one file on top of the commit under test')
    print(f'sabotage {NAME} committed on {commit[:12]}')


if __name__ == '__main__':
    apply(sys.argv[1], sys.argv[2])
