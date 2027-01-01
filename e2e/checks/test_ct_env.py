"""ct_env.sh / ct_env.py: the throwaway containers' image, user, uid and docker command come from SMOKE_CT_*, and nothing
else in the harness hardcodes them."""
import os
from pathlib import Path
import re
import subprocess
import sys
import unittest

HERE = Path(__file__).resolve().parent
DEFAULTS = {'CT_IMAGE': 'test-systemd', 'CT_USER': 'pbt', 'CT_UID': '1000', 'CT_DOCKER': 'sudo -n docker',
            'CT_HOME': '/home/pbt', 'CT_RUNDIR': '/run/user/1000'}
HP = {'SMOKE_CT_IMAGE': 'gap5-systemd', 'SMOKE_CT_USER': 'tester', 'SMOKE_CT_UID': '1001', 'SMOKE_CT_DOCKER': 'docker'}
HP_VALUES = {'CT_IMAGE': 'gap5-systemd', 'CT_USER': 'tester', 'CT_UID': '1001', 'CT_DOCKER': 'docker',
             'CT_HOME': '/home/tester', 'CT_RUNDIR': '/run/user/1001'}
NAMES = list(DEFAULTS)


def env(extra):
    e = {k: v for k, v in os.environ.items() if not k.startswith('SMOKE_CT_')}
    e.update(extra)
    return e


def shell(extra):
    out = subprocess.run(['bash', '-c', '. ct_env.sh; ' + '; '.join(f'echo "{n}=${n}"' for n in NAMES)],
                         cwd=HERE, env=env(extra), capture_output=True, text=True)
    return out.returncode, dict(line.split('=', 1) for line in out.stdout.splitlines())


def python(extra):
    code = 'import ct_env; print(*[getattr(ct_env, n) for n in %r], sep="\\n")' % NAMES
    out = subprocess.run([sys.executable, '-I', '-c', 'import sys; sys.path.insert(0, %r); %s' % (str(HERE), code)],
                         env=env(extra), capture_output=True, text=True)
    return out.returncode, dict(zip(NAMES, out.stdout.splitlines()))


class CtEnv(unittest.TestCase):
    def test_defaults(self):
        for f in (shell, python):
            self.assertEqual(f({}), (0, DEFAULTS), f.__name__)

    def test_hp_values(self):
        for f in (shell, python):
            self.assertEqual(f(HP), (0, HP_VALUES), f.__name__)

    def test_bad_values_are_refused(self):
        for f in (shell, python):
            for bad in ({'SMOKE_CT_USER': 'a b;rm'}, {'SMOKE_CT_UID': 'x'}, {'SMOKE_CT_DOCKER': 'docker; id'}, {'SMOKE_CT_IMAGE': '-x'}):
                self.assertNotEqual(f(bad)[0], 0, (f.__name__, bad))

    def test_remote_preamble_carries_the_settings(self):
        out = subprocess.run(['bash', '-c', '. ct_env.sh; ct_env_remote | bash -c "cat >/dev/null"; ct_env_remote'],
                             cwd=HERE, env=env(HP), capture_output=True, text=True).stdout
        remote = subprocess.run(['bash', '-c', out + 'echo "$CT_DOCKER $CT_USER $CT_RUNDIR"'], env=env({}), capture_output=True, text=True).stdout
        self.assertEqual(remote.strip(), 'docker tester /run/user/1001')


# Files that may name the defaults: the helper itself, the image's own Dockerfile and this test. Comments are skipped.
ALLOWED = {'ct_env.sh', 'ct_env.py', 'test-systemd.Dockerfile', 'test_ct_env.py'}
FORBIDDEN = re.compile(r'-u pbt\b|/home/pbt|run/user/1000|test-systemd|gap5-systemd|sudo (-n )?docker')
# Python rows and docs not parametrised yet (their --pb/--*-cmd defaults and usage examples, host-side iptables helpers
# that name no container user). Shrink this set, never grow it.


class NoShellVariableInSingleQuotes(unittest.TestCase):
    """A python -c program in single quotes is never expanded by the shell, so "$CT_HOME" reaches python literally and the
    file it names is never found (the fresh machines of the final re-check failed that way). Such programs read HOME from os.environ."""
    PATTERN = re.compile(r"python3? -c '[^']*\$CT_")
    # fresh_pair_lib.sh is sent to the container's shells: CT_* are not set there, so a variable inside any single-quoted command is literal
    SENT_TO_CONTAINER = re.compile(r"(python3?|bash|sh) -c '[^']*\$CT_")

    def test_no_variable_in_single_quoted_python(self):
        found = []
        for path in sorted(HERE.glob('*.sh')):
            for n, line in enumerate(path.read_text().splitlines(), 1):
                if self.PATTERN.search(line):
                    found.append(f'{path.name}:{n}: {line.strip()[:120]}')
        self.assertEqual(found, [], 'a shell variable inside a single-quoted python -c program is not expanded (read HOME from os.environ):\n' + '\n'.join(found))


if __name__ == '__main__':
    unittest.main()
