"""G-07 judges pb's refusals of root by the product's words: these literal strings pass, every other one fails."""
import contextlib
import json
import os
import subprocess
import tempfile
import time
import types
import unittest
from unittest import mock

from e2e.platforms.base import Result
from e2e.suites.golden import g07_docker as g07

# the stock container's refusals have to say this much until the product's exact text is fixed
STOCK = 'Root cannot sign in here. Run pb as the service user: `docker exec -u paperboat <container> pb login`.'
USERRUN = ("Paperboat's service on this machine runs as user pbuser (uid 4711), not root. Run pb as that user, for "
           "example `docker exec -u pbuser <container> pb ...`.")
WANT_USERRUN = g07.SERVICE_USER_REFUSAL.format(name='pbuser', uid='4711')


def answer(message, code=2):
    """pb --json's failure as Go prints it: `<` and `>` escaped."""
    text = json.dumps({'schema_version': '1.0', 'ok': False,
                       'error': {'code': 'invalid_invocation', 'category': 'usage', 'message': message}})
    return Result(code, text.replace('<', '\\u003c').replace('>', '\\u003e') + '\n', '', 0.1, 'pb')


class Refusals(unittest.TestCase):
    def test_the_products_own_words_pass(self):
        self.assertEqual(WANT_USERRUN, USERRUN)
        self.assertIsNone(g07.refusal_problem(answer(USERRUN), USERRUN))

    def test_old_guessed_and_wrong_messages_fail(self):
        not_running = ("This computer's Paperboat service is not running, so the command could not be sent. Run "
                       "`pb login` to start it (or `pb doctor` to see why it stopped), then retry.")
        wrong = [
            not_running, 'service runs as user 4711; run pb as that user', STOCK,
            "Paperboat's service on this machine runs as user uid 4711, not root. Run pb as that user, for "
            'example `docker exec -u 4711 <container> pb ...`.',
            USERRUN.replace('4711', '47110'), USERRUN.replace('4711', '10001'),
            USERRUN.replace('pbuser', 'paperboat'), USERRUN + ' Then retry.']
        for message in wrong:
            with self.subTest(message=message):
                self.assertIn('JSON error message', g07.refusal_problem(answer(message), USERRUN))

    def test_a_stock_refusal_must_say_to_run_pb_as_the_service_user(self):
        self.assertIsNone(g07.stock_refusal_problem(answer(STOCK)))
        # what pb on main before the fix said to root's pb send
        signed_out = ('Paperboat sign-in credentials are unavailable. Run `pb login` and approve this CLI in your '
                      'browser.')
        for message in (signed_out, 'run pb as user paperboat', 'use docker exec -u paperboat',
                        STOCK.replace('-u paperboat', '-u root')):
            with self.subTest(message=message):
                self.assertIn('prints no docker exec command', g07.stock_refusal_problem(answer(message)))
        self.assertIn('exited 0', g07.stock_refusal_problem(answer(STOCK, code=0)))
        self.assertIsNotNone(g07.stock_refusal_problem(Result(2, STOCK, '', 0.1, 'pb')), 'not in a JSON error')

    def test_the_send_is_run_with_the_flags_the_message_prints(self):
        def flags(command):
            return g07.printed_flags(f'Run it as the service user: `{command}`.')
        self.assertEqual(g07.printed_flags(STOCK), ['-u', 'paperboat'])
        self.assertEqual(flags('docker exec -u paperboat -e HOME=/var/lib/paperboat <container> pb send <file>'),
                         ['-u', 'paperboat', '-e', 'HOME=/var/lib/paperboat'])
        self.assertEqual(flags('docker exec -it -u paperboat <container> pb login'), ['-u', 'paperboat'])
        # nothing but these flags reaches the Docker host's command line
        for command in ('docker exec -u paperboat -e HOME=$(id) <container> pb send',
                        'docker exec -u paperboat; id <container> pb send',
                        'docker exec --privileged -u paperboat <container> pb send'):
            with self.subTest(command=command):
                self.assertIsNone(flags(command))

    def test_a_link_pb_printed_is_registered_as_a_secret(self):
        hidden = []
        printed = '{"ok":true,"data":{"approval_url":"https://example.test/a/one?x=1\\u0026y=2"}}'
        g07.hide_links(types.SimpleNamespace(secret=hidden.append), Result(124, printed, '', 60, 'pb'))
        self.assertEqual(hidden, ['https://example.test/a/one?x=1&y=2'])

    def test_the_right_words_with_exit_0_or_outside_the_json_error_fail(self):
        self.assertIn('exited 0', g07.refusal_problem(answer(USERRUN, code=0), USERRUN))
        for result in (Result(2, USERRUN, '', 0.1, 'pb'), Result(124, '', '', 60, 'pb')):
            self.assertIsNotNone(g07.refusal_problem(result, USERRUN))

    def test_root_is_asked_to_login_send_and_read_the_inbox_and_every_miss_is_reported(self):
        ran, failures = [], []

        def pb(*command, **_how):
            ran.append(command[0])
            return answer(USERRUN) if command[0] == 'inbox' else answer('something else')

        @contextlib.contextmanager
        def step(_name, **_how):
            yield

        t = types.SimpleNamespace(step=step, unique=lambda prefix: prefix, broken=lambda name: False,
                                  secret=lambda value: value,
                                  check=lambda ok, why: None if ok else failures.append(why))
        box = mock.MagicMock(pb=pb)
        with mock.patch.object(g07, 'service_account', lambda t, box: ('pbuser', '4711')), \
                mock.patch.object(g07.common, 'random_file', lambda *a: 'digest'):
            g07.root_refused(t, box, types.SimpleNamespace(name='peer'))
        self.assertEqual(ran, ['inbox', 'send', 'login'])
        self.assertEqual(len(failures), 1)
        self.assertNotIn('pb inbox as root', failures[0])
        self.assertIn('pb send as root', failures[0])
        self.assertIn('pb login as root', failures[0])

class SendDaemon(unittest.TestCase):
    """The second send passes only if the very daemon that served the first one is still the one there is."""

    def problems(self, first, now):
        failures = []
        t = types.SimpleNamespace(check=lambda ok, why: None if ok else failures.append(why))
        with mock.patch.object(g07, 'send_daemons', lambda box: now):
            g07.same_send_daemon(t, None, first)
        return failures

    def test_only_the_same_pid_with_the_same_start_time_passes(self):
        self.assertEqual(self.problems((41, 900), [(41, 900)]), [])
        replaced = {'a new process': [(57, 1200)], 'a reused pid': [(41, 1200)], 'none left': [],
                    'a second one beside it': [(41, 900), (57, 1200)]}
        for what, now in replaced.items():
            with self.subTest(what):
                self.assertIn('did not survive', self.problems((41, 900), now)[0])

    @unittest.skipUnless(os.path.isdir('/proc/self'), 'reads /proc')
    def test_the_scan_names_a_daemon_by_pid_and_start_time(self):
        with tempfile.TemporaryDirectory() as folder:
            with open(os.path.join(folder, 'daemon'), 'w') as script:
                script.write('sleep 30; true\n')
            # argv: sh daemon --config x, which is where `pb daemon --config <file>` has its words
            fake = subprocess.Popen(['sh', 'daemon', '--config', 'x'], cwd=folder, start_new_session=True)
            try:
                def scan(command, **_how):
                    out = str(os.getuid()) + '\n' if command.startswith('id -u') else \
                        subprocess.run(['sh', '-c', command], capture_output=True, text=True, timeout=60).stdout
                    return Result(0, out, '', 0.1, command)
                box = types.SimpleNamespace(sh=scan)
                for _ in range(50):
                    found = dict(g07.send_daemons(box))
                    if fake.pid in found:
                        break
                    time.sleep(0.1)
                with open(f'/proc/{fake.pid}/stat') as stat:
                    started = int(stat.read().rsplit(')', 1)[1].split()[19])
                self.assertEqual(found.get(fake.pid), started)
            finally:
                os.killpg(fake.pid, 9)
                fake.wait(timeout=30)

class RootState(unittest.TestCase):
    """Before pb uninstall the harness takes back only the diagnostics the refused root commands wrote."""
    EVENTS = 'diagnostics/events-01796086121804126119-00.ndjson'

    def setUp(self):
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.state = os.path.join(folder.name, 'paperboat')  # stands for /root/.local/state/paperboat
        self.parent = folder.name

    def leave(self, *files):
        for sub in ('diagnostics', 'run'):
            os.makedirs(os.path.join(self.state, sub))
        for name in files:
            with open(os.path.join(self.state, name), 'w') as made:
                made.write('x')

    def remove(self, before=()):
        failures = []

        @contextlib.contextmanager
        def step(_name, **_how):
            yield

        def check(ok, why):
            if not ok:
                failures.append(why)
                raise AssertionError(why)

        def sh(script, **_how):
            done = subprocess.run(['sh', '-c', script], capture_output=True, text=True, timeout=60)
            return Result(done.returncode, done.stdout, done.stderr, 0.1, script)

        t = types.SimpleNamespace(step=step, check=check, note=lambda *a: None)
        with mock.patch.object(g07, 'ROOT_STATE', self.state), contextlib.suppress(AssertionError):
            g07.remove_refusal_diagnostics(t, types.SimpleNamespace(sh=sh), list(before))
        return failures

    def test_only_diagnostics_are_removed_and_nothing_above_them(self):
        self.leave('diagnostics/writer.lock', self.EVENTS)
        self.assertEqual(self.remove(), [])
        self.assertFalse(os.path.exists(self.state))
        self.assertTrue(os.path.isdir(self.parent))

    def test_nothing_left_is_fine(self):
        self.assertEqual(self.remove(), [])

    def test_anything_else_stays_whole(self):
        for extra in ('machine-identity.json', 'run/control.sock', 'diagnostics/other', 'a link'):
            with self.subTest(extra):
                self.setUp()
                self.leave('diagnostics/writer.lock')
                if extra == 'a link':
                    os.symlink('/etc/hostname', os.path.join(self.state, self.EVENTS))
                else:
                    self.leave_file(extra)
                self.assertIn('nothing removed', self.remove()[0])
                self.assertTrue(os.path.exists(os.path.join(self.state, 'diagnostics/writer.lock')))

    def leave_file(self, name):
        with open(os.path.join(self.state, name), 'w') as made:
            made.write('x')

    def test_state_that_was_there_before_is_not_theirs(self):
        self.leave('diagnostics/writer.lock')
        self.assertIn('was there before', self.remove(before=['d '])[0])
        self.assertTrue(os.path.exists(os.path.join(self.state, 'diagnostics/writer.lock')))


if __name__ == '__main__':
    unittest.main()
