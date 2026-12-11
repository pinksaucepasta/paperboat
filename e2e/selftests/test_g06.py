"""G-06 (Windows install): the registration and the pure helpers the new steps share: the managed_ssh doctor check,
the named second-user refusal, qwinsta session parsing, and the job launcher's two modes. No device."""
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import g06_install_windows as g06

NAMED = 'pb: Paperboat on this computer is used by alice. An administrator can change that with pb set --user from an elevated terminal.'
NAMELESS = 'pb: Paperboat on this computer is used by another account. An administrator can change that with pb set --user from an elevated terminal.'

QWINSTA = (' SESSIONNAME       USERNAME                 ID  STATE   TYPE        DEVICE\r\n'
           ' services                                    0  Disc\r\n'
           ' console           alice                     1  Active\r\n'
           ' rdp-tcp#2         bob                       2  Disc\r\n')


class Row(unittest.TestCase):
    def test_registered_for_windows_with_the_sabotages_the_steps_need(self):
        test = meta.load('G-06')
        self.assertEqual(tuple(test.platforms), (P.WINDOWS,))
        self.assertEqual(set(test.breaks), {'service-stopped', 'sshd-stopped', 'sshd-deleted', 'operator-unnamed'})
        joined = ' '.join(test.asserts).lower()
        for words in ('managed_ssh', 'paperboatsshd', 'named', 's4u', 'restricted job', 'outlives'):
            self.assertIn(words, joined)


class ManagedSSH(unittest.TestCase):
    def test_the_check_is_found_by_code_and_absent_is_empty(self):
        report = {'checks': [{'code': 'hostd', 'status': 'pass'},
                             {'code': 'managed_ssh', 'status': 'warning', 'summary': 'installed but not running'}]}
        self.assertEqual(g06.managed_ssh_check(report)['status'], 'warning')
        self.assertEqual(g06.managed_ssh_check({'checks': []}), {})
        self.assertEqual(g06.managed_ssh_check({}), {})


class NamedRefusal(unittest.TestCase):
    def test_the_named_sentence_passes(self):
        self.assertEqual(g06.named_refusal_problem(2, NAMED, 'alice'), '')
        self.assertEqual(g06.named_refusal_problem(2, NAMED.replace('alice', 'WINHOST\\alice'), 'alice'), '')

    def test_the_unnamed_sentence_fails_even_when_refused(self):
        self.assertIn('unnamed', g06.named_refusal_problem(2, NAMELESS, 'alice'))

    def test_a_success_a_hang_a_crash_or_another_name_fails(self):
        for code, output, why in ((0, NAMED, 'not refused'), (124, NAMED, 'no answer'),
                                  (2, 'panic: boom', 'crashed'), (None, '', 'did not start'),
                                  (2, NAMED.replace('alice', 'carol'), 'does not name'),
                                  (2, 'pb: something else', 'used by')):
            with self.subTest(code=code, output=output[:30]):
                self.assertIn(why, g06.named_refusal_problem(code, output, 'alice'))


class Sessions(unittest.TestCase):
    def test_the_session_id_follows_the_username(self):
        self.assertEqual(g06.qwinsta_session(QWINSTA, 'alice'), 1)
        self.assertEqual(g06.qwinsta_session(QWINSTA, 'BOB'), 2)

    def test_no_session_for_the_user_is_none(self):
        self.assertIsNone(g06.qwinsta_session(QWINSTA, 'carol'))
        self.assertIsNone(g06.qwinsta_session('', 'alice'))
        self.assertIsNone(g06.qwinsta_session('alice', 'alice'))  # a name with no id after it is not a session


class JobLauncher(unittest.TestCase):
    def test_both_modes_are_the_two_job_limit_sets_the_steps_need(self):
        self.assertIn('LIMIT_KILL_ON_JOB_CLOSE', g06.JOBRUN_CSHARP)
        self.assertIn('LIMIT_BREAKAWAY_OK', g06.JOBRUN_CSHARP)
        self.assertIn('mode == "breakaway"', g06.JOBRUN_CSHARP)  # restricted gets kill-on-close alone: breakaway denied
        self.assertIn('AssignProcessToJobObject', g06.JOBRUN_CSHARP)  # assigned suspended, before it can run free
        self.assertIn('CloseHandle(job)', g06.JOBRUN_CSHARP)  # the job closes inside the launcher, before it returns

    def test_the_exit_code_is_the_marker_the_steps_parse(self):
        self.assertIsNotNone(g06.JOBRUN_EXIT.search('jobrun exit 2'))
        self.assertIsNotNone(g06.JOBRUN_EXIT.search('jobrun exit -1'))
        self.assertIsNone(g06.JOBRUN_EXIT.search('jobrun failed'))


if __name__ == '__main__':
    unittest.main()
