"""The control transport asks again when the shared jump host refused the channel (ssh exits 255 at once, the remote
command never started); no other failure is retried. Over a fake subprocess.run."""
import subprocess
import unittest
from unittest import mock

from e2e.fixtures import browser, build
from e2e.platforms import ssh
from e2e.platforms.ssh import SshHost

REFUSED = (b'channel 0: open failed: administratively prohibited: open failed\nstdio forwarding failed\n'
           b'Connection closed by UNKNOWN port 65535\n')


def done(code, out=b'', err=b''):
    return subprocess.CompletedProcess([], code, out, err)


class Retry(unittest.TestCase):
    def run_host(self, answers, command='pb version --json'):
        calls, slept = [], []

        def fake(argv, **kwargs):
            calls.append(argv)
            answer = answers[min(len(calls), len(answers)) - 1]
            if isinstance(answer, Exception):
                raise answer
            return answer
        with mock.patch.object(ssh.subprocess, 'run', fake), mock.patch.object(ssh.time, 'sleep', slept.append):
            result = SshHost('linuxpool-47').run(command)
        return result, calls, slept

    def test_a_refused_channel_is_asked_again_and_the_answer_is_the_commands(self):
        result, calls, slept = self.run_host([done(255, b'', REFUSED), done(255, b'', REFUSED), done(0, b'{"ok":true}')])
        self.assertEqual((result.code, result.stdout), (0, '{"ok":true}'))
        self.assertEqual(len(calls), 3)
        self.assertEqual(slept, [2, 2])

    def test_it_gives_up_after_five_retries_and_reports_the_refusal(self):
        result, calls, slept = self.run_host([done(255, b'', REFUSED)])
        self.assertEqual(result.code, 255)
        self.assertIn('administratively prohibited', result.stderr)
        self.assertEqual(len(calls), 6)  # the first try and five more
        self.assertEqual(slept, [2] * 5)

    def test_no_other_255_is_retried(self):
        for err in (b'Connection closed by UNKNOWN port 65535\n', b'client_loop: send disconnect: Broken pipe\n',
                    b'Connection to x closed by remote host.\n',
                    b'channel 0: open failed: administratively prohibited: open failed\n'):  # without the second line
            result, calls, _ = self.run_host([done(255, b'', err)])
            self.assertEqual((result.code, len(calls)), (255, 1), err)

    def test_a_connection_that_never_opened_is_asked_again_three_times_with_backoff(self):
        for err in (b'ssh: connect to host x port 22: Connection refused\n',
                    b'channel 0: open failed: connect failed: Connection refused\nstdio forwarding failed\n',
                    b'Connection timed out during banner exchange\n'):
            result, calls, slept = self.run_host([done(255, b'', err)])
            self.assertEqual((result.code, len(calls), slept), (255, 4, [2, 5, 10]), err)
        result, calls, slept = self.run_host([done(255, b'', b'ssh: connect to host x port 22: Connection refused\n'),
                                              done(0, b'ok')])
        self.assertEqual((result.code, result.stdout, slept), (0, 'ok', [2]))

    def test_other_exit_codes_and_a_timeout_are_never_retried(self):
        for answer in (done(1, b'', REFUSED), done(0, b'', REFUSED), done(127, b'', b'not found')):
            _, calls, _ = self.run_host([answer])
            self.assertEqual(len(calls), 1)
        result, calls, _ = self.run_host([subprocess.TimeoutExpired('ssh', 5)])
        self.assertEqual((result.code, len(calls)), (124, 1))

    def test_a_long_command_that_ended_this_way_was_started_and_is_not_asked_again(self):
        clock = iter([0.0, 30.0, 30.0, 31.0])
        with mock.patch.object(ssh.time, 'monotonic', lambda: next(clock)):
            self.assertFalse(ssh.refused_channel(255, REFUSED, 30.0))
        self.assertTrue(ssh.refused_channel(255, REFUSED, 0.5))

    def test_the_browser_runner_and_the_build_host_ask_again_too(self):
        answers = [done(255, b'', REFUSED), done(0, b'hello', b'')]
        for make in (lambda: build.BuildHost('hermes').run('echo hello'),
                     lambda: browser.BrowserHost.ssh(mock.Mock(alias='linuxpool-47'), 'echo hello')):
            calls = []
            with mock.patch.object(ssh.subprocess, 'run', lambda argv, **kw: calls.append(argv) or answers[len(calls) - 1]), \
                    mock.patch.object(ssh.time, 'sleep', lambda s: None):
                made = make()
            self.assertEqual(len(calls), 2)
            code = made.code if hasattr(made, 'code') else made[0]
            self.assertEqual(code, 0)


if __name__ == '__main__':
    unittest.main()
