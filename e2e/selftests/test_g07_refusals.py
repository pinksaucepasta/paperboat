"""G-07 judges pb's refusals of root by the product's words: these literal strings pass, every other one fails."""
import contextlib
import json
import types
import unittest
from unittest import mock

from e2e.platforms.base import Result
from e2e.suites.golden import g07_docker as g07

STOCK = ("This container's machine is already enrolled by its Paperboat service; pb send and pb inbox work without "
         "signing in. To sign in as a user, run pb as the service user, for example "
         "`docker exec -u paperboat <container> pb login`.")
USERRUN = ("Paperboat's service on this machine runs as user pbuser (uid 4711), not root. Run pb as that user, for "
           "example `docker exec -u pbuser <container> pb ...`.")
WANT_STOCK = g07.FOREGROUND_LOGIN_REFUSAL.format(name='paperboat')
WANT_USERRUN = g07.SERVICE_USER_REFUSAL.format(name='pbuser', uid='4711')


def answer(message, code=2):
    """pb --json's failure as Go prints it: `<` and `>` escaped."""
    text = json.dumps({'schema_version': '1.0', 'ok': False,
                       'error': {'code': 'invalid_invocation', 'category': 'usage', 'message': message}})
    return Result(code, text.replace('<', '\\u003c').replace('>', '\\u003e') + '\n', '', 0.1, 'pb')


class Refusals(unittest.TestCase):
    def test_the_products_own_words_pass(self):
        self.assertEqual((WANT_STOCK, WANT_USERRUN), (STOCK, USERRUN))
        for want in (STOCK, USERRUN):
            self.assertIsNone(g07.refusal_problem(answer(want), want))

    def test_old_guessed_and_wrong_messages_fail(self):
        not_running = ("This computer's Paperboat service is not running, so the command could not be sent. Run "
                       "`pb login` to start it (or `pb doctor` to see why it stopped), then retry.")
        wrong = {
            STOCK: [not_running, 'run pb daemon --foreground in this container', USERRUN,
                    STOCK.replace('-u paperboat', '-u root'), STOCK.replace('-u paperboat', '-u 10001')],
            USERRUN: [not_running, 'service runs as user 4711; run pb as that user', STOCK,
                      "Paperboat's service on this machine runs as user uid 4711, not root. Run pb as that user, for "
                      'example `docker exec -u 4711 <container> pb ...`.',
                      USERRUN.replace('4711', '47110'), USERRUN.replace('4711', '10001'),
                      USERRUN.replace('pbuser', 'paperboat'), USERRUN + ' Then retry.'],
        }
        for want, messages in wrong.items():
            for message in messages:
                with self.subTest(message=message):
                    self.assertIn('JSON error message', g07.refusal_problem(answer(message), want))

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


if __name__ == '__main__':
    unittest.main()
