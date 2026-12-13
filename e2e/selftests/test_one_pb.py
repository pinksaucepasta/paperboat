"""One pb per computer (F23-01, fixtures/one_pb.py): what counts as a refusal, what each OS is asked to do, and which
rows run it. The devices are made up; what their shells would answer is given."""
import inspect
import json
import subprocess
from types import SimpleNamespace
import unittest

from e2e.core import verdict as V
from e2e.fixtures import one_pb
from e2e.suites.golden import g05_install_macos, g06_install_windows, g39_machines_teams

SAID = 'Paperboat on this computer is used by alice. An administrator can change that with sudo pb set --user.'


class Ticket:
    def __init__(self):
        self.cleanups, self.secrets = [], []

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def cleanup(self, action, what):
        self.cleanups.append((what, action))

    def secret(self, value):
        self.secrets.append(value)
        return value

    def redact(self, text):
        for value in self.secrets:
            text = text.replace(value, '<secret>')
        return text

    def unique(self, prefix):
        return f'{prefix}-abc-12'


def result(code, out=''):
    done = SimpleNamespace(code=code, stdout=out, output=out)
    done.ok = lambda: done
    return done


class Computer:
    """The operator's paired machine; `answer` is what the second user's pb says."""

    def __init__(self, os='linux', answer=(1, SAID), may_sudo=False, left='', root=0, pids=(7, 7), report=None,
                 made=(), system=('pb 1', 'pb 1')):
        self.os, self.answer, self.may_sudo, self.left, self.root = os, answer, may_sudo, left, root
        self.pids, self.report, self.scripts, self.inputs = list(pids), report, [], []
        self.made, self.system, self.listings = list(made), list(system), 0

    def sh(self, script, input=None, **_):
        self.scripts.append(script)
        if script == one_pb.SYSTEM[self.os]:
            return result(0, self.system.pop(0))
        if script.startswith('sudo -n find ') and '-name pb' not in script:  # the account's files, around install
            self.listings += 1
            return result(0, '\n'.join(['/h/.profile'] + (self.made if self.listings > 1 else [])))
        if input is not None:
            self.inputs.append(json.loads(input))
            if self.report is not None:
                return result(*self.report)
            code, out = self.answer
            return result(0, json.dumps({'results': [{'code': code, 'output': out}] * len(self.inputs[-1]['lines']),
                                         'left': self.left.split(), 'made': self.made}))
        if script in ('id -un', '$env:USERNAME'):
            return result(0, 'alice\n')
        if script.endswith('sudo -n true'):
            return result(0 if self.may_sudo else 1)
        if ' env -i ' in script:
            return result(*self.answer)
        if script.startswith('sudo -n find '):
            return result(0, self.left)
        if script == 'sudo -n /usr/local/bin/pb status':
            return result(self.root, 'ok')
        return result(0)

    def pb(self, *args, **_):
        return result(0, 'ok')

    def host_state(self):
        return {'pid': self.pids.pop(0)}


class Check(unittest.TestCase):
    def run_check(self, computer, added=()):
        lists = [[{'id': 'm1'}], [{'id': 'm1'}] + [{'id': item} for item in added]]  # before, after
        ticket = Ticket()
        one_pb.one_pb_per_computer(ticket, SimpleNamespace(machines=lambda: lists.pop(0)), computer)
        return ticket

    def failure(self, computer, **how):
        with self.assertRaises(V.CheckFailed) as caught:
            self.run_check(computer, **how)
        return str(caught.exception)

    def test_install_and_uninstall_answer_for_themselves(self):
        sudo = 'Removing the Paperboat system runtime needs administrator rights (sudo)'
        for args, code, output, why in ((('install',), 0, 'Paperboat 1 is already installed at /x; nothing changed.', ''),
                                        (('install',), 0, 'Installed Paperboat 1', 'already installed'),
                                        (('install',), 1, sudo, ''),
                                        (('uninstall', '--yes'), 1, sudo, ''),
                                        (('uninstall', '--yes'), 0, 'Uninstalled', 'was not refused'),
                                        (('install',), 1, 'pb: The operation timed out.', 'needs an administrator'),
                                        (('status',), 1, sudo, 'does not say'), (('status',), 0, SAID, 'was not refused')):
            with self.subTest(args=args, code=code, output=output):
                got = one_pb.refusal_problem(args, code, output, 'alice')
                self.assertIn(why, got) if why else self.assertEqual(got, '')

    def test_only_a_windows_standard_user_may_be_told_another_account_without_its_name(self):
        said = 'Paperboat on this computer is used by another account. An administrator can change that with pb set --user from an elevated terminal.'
        self.assertEqual(one_pb.refusal_problem(('status',), 2, said, 'alice', windows=True), '')
        self.assertIn('does not say', one_pb.refusal_problem(('status',), 2, said, 'alice'))
        self.run_check(Computer(os='windows', answer=(2, said)))
        self.assertIn('does not say', self.failure(Computer(os='linux', answer=(2, said))))

    def test_a_hang_a_crash_a_success_or_a_generic_error_is_not_a_refusal(self):
        for answer, why in (((124, ''), 'no answer within 60 s'), ((2, 'panic: nil map'), 'crashed'),
                            ((0, SAID), 'was not refused'), ((1, 'pb: The operation timed out.'), 'does not say'),
                            ((1, 'needs administrator rights (sudo), alice'), 'does not say'),
                            ((1, 'managed by another account'), 'does not say')):
            for os in ('linux', 'macos', 'windows'):
                with self.subTest(os=os, answer=answer):
                    self.assertIn(why, self.failure(Computer(os=os, answer=answer)))

    def test_anything_of_their_own_a_new_record_or_a_restarted_host_child_fails(self):
        for os in ('linux', 'macos', 'windows'):
            with self.subTest(os=os):
                self.assertIn('of their own', self.failure(Computer(os=os, left='/x/runtime/machine-registration.json')))
                self.assertIn("1 before, 2 after (['m2'])", self.failure(Computer(os=os), added=('m2',)))
                self.assertIn('install made files', self.failure(Computer(os=os, made=['/h/.local/state/paperboat/x'])))
                self.assertIn('services changed', self.failure(Computer(os=os, system=('pb 1', 'pb 2'))))
                self.assertIn('host child changed from pid 7 to 9', self.failure(Computer(os=os, pids=(7, 9))))

    def test_root_must_work_on_linux_and_macos(self):
        for os in ('linux', 'macos'):
            self.assertIn('pb status by root exit 1', self.failure(Computer(os=os, root=1)))

    def test_linux_makes_a_user_without_sudo_and_removes_them(self):
        computer = Computer()
        ticket = self.run_check(computer)
        asked = [script for script in computer.scripts if ' env -i ' in script]
        self.assertEqual(len(asked), len(one_pb.refused_commands('x')))
        for script in asked:
            self.assertIn('HOME=/home/pbe2eb', script)
            self.assertIn(' 60 /usr/local/bin/pb ', script)
        self.assertTrue(any(script.startswith('sudo -n useradd -m ') for script in computer.scripts))
        self.assertFalse(any('usermod' in script or '-aG' in script for script in computer.scripts))
        ticket.cleanups[0][1]()
        self.assertIn('userdel -r pbe2eb', computer.scripts[-1])

    def test_macos_makes_a_staff_user_outside_admin_and_removes_them(self):
        computer = Computer(os='macos')
        ticket = self.run_check(computer)
        made = next(script for script in computer.scripts if 'dscl . -create' in script)
        self.assertIn('PrimaryGroupID 20;', made)
        self.assertNotIn('admin', made)
        self.assertTrue(all('HOME=/Users/pbe2eb' in script for script in computer.scripts if ' env -i ' in script))
        ticket.cleanups[0][1]()
        self.assertIn('dscl . -delete /Users/pbe2eb', computer.scripts[-1])

    def test_a_host_that_lets_the_new_account_sudo_is_no_proof(self):
        for os in ('linux', 'macos'):
            with self.assertRaises(V.SetupError):
                self.run_check(Computer(os=os, may_sudo=True))

    def test_windows_runs_the_commands_as_a_limited_standard_user_with_no_password_on_a_command_line(self):
        computer = Computer(os='windows')
        ticket = self.run_check(computer)
        script, request = next(s for s in computer.scripts if 'New-LocalUser' in s), computer.inputs[0]
        self.assertIn('-RunLevel Limited', script)
        self.assertIn("-SID 'S-1-5-32-545'", script)
        self.assertNotIn('S-1-5-32-544', script)  # never an administrator
        self.assertIn('public class LsaRights', script)
        self.assertNotIn(request['password'], script)
        self.assertIn(request['password'], ticket.secrets)
        self.assertEqual(request['lines'][0], 'status')
        self.assertIn(one_pb.WINDOWS_PB, request['runner'])
        ticket.cleanups[0][1]()
        self.assertIn(f"Remove-LocalUser -Name '{request['user']}'", computer.scripts[-1])

    def test_windows_commands_that_did_not_run_are_a_setup_failure_not_a_pass(self):
        for report in ((1, 'Access is denied'), (0, ''), (0, '{"results": [], "left": []}')):
            with self.subTest(report=report), self.assertRaises(V.SetupError):
                self.run_check(Computer(os='windows', report=report))

    def test_the_bound_kills_a_program_that_ignores_the_alarm(self):
        stubborn = "trap '' ALRM TERM; sleep 30"
        done = subprocess.run(['sh', '-c', f'{one_pb.BOUNDED} 1 sh -c "{stubborn}"'], timeout=20, check=False,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.assertEqual(done.returncode, 124)
        self.assertEqual(subprocess.run(['sh', '-c', f"{one_pb.BOUNDED} 5 sh -c 'exit 3'"], timeout=20,
                                        check=False).returncode, 3)

    def test_each_os_has_a_row(self):
        for module in (g05_install_macos, g06_install_windows, g39_machines_teams):
            self.assertIn('one_pb.one_pb_per_computer(', inspect.getsource(module), module.__name__)


if __name__ == '__main__':
    unittest.main()
