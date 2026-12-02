"""The judges of e2e/fixtures/product_checks.py (what the 2026-12 product fixes say) with real failing cases, and the
rows' wiring to them. Product wording comes from integ/launch-batch."""
import json
import shutil
import types
import unittest
from pathlib import Path

from e2e.core import meta, platforms as P, verdict as V
from e2e.fixtures import product_checks as pc
from e2e.platforms.base import Result
from e2e.suites.golden import g13_ssh

GOLDEN = Path(__file__).resolve().parents[1] / 'suites' / 'golden'
TAKEN_MESSAGE = ('A machine with this name is already in your account. Pair with another name (pb pair --name <name>), '
                 'or remove the old machine with `pb machine revoke <name>`, then create a new enrollment and retry.')


def source(name):
    return (GOLDEN / name).read_text(encoding='utf-8')


class NameTaken(unittest.TestCase):
    def test_the_products_refusal_passes(self):
        self.assertEqual(pc.name_refusal_problems(1, TAKEN_MESSAGE), [])

    def test_a_success_a_timeout_or_a_vague_refusal_fails(self):
        self.assertTrue(pc.name_refusal_problems(0, TAKEN_MESSAGE))
        self.assertTrue(any('in time' in p for p in pc.name_refusal_problems(124, TAKEN_MESSAGE)))
        self.assertTrue(pc.name_refusal_problems(1, 'pairing failed'))
        self.assertTrue(pc.name_refusal_problems(1, 'The name is already in your account.'))  # no fix named

    def test_the_derived_name_gets_the_next_suffix(self):
        for alias in ('g08-1', 'g08-2', 'g08-17'):
            self.assertEqual(pc.suffix_problems('g08', alias), [], alias)
        for alias in ('g08', 'g08x', 'g08-', 'g08-a', 'other-1', '', None):
            self.assertTrue(pc.suffix_problems('g08', alias), alias)

    def test_the_dialog_must_name_the_taken_name_and_withhold_the_command(self):
        good = {'problem': 'A machine named g08-ab already exists in Personal. Choose another name.', 'hint': True,
                'command': False}
        self.assertEqual(pc.dialog_problems(good, 'g08-AB'), [])
        self.assertTrue(pc.dialog_problems({**good, 'command': True}, 'g08-ab'))
        self.assertTrue(pc.dialog_problems({**good, 'hint': False}, 'g08-ab'))
        self.assertTrue(pc.dialog_problems({**good, 'problem': 'A machine named other already exists in X. Choose another name.'}, 'g08-ab'))
        self.assertTrue(pc.dialog_problems({'hint': True}, 'g08-ab'))

    def test_the_approval_link_must_be_an_https_address(self):
        self.assertEqual(pc.approval_link_problems('https://example.test/cli/authorize?code=ABCD'), [])
        for link in ('', None, 'http://example.test/x', 'https://', 'ABCD-EFGH'):
            self.assertTrue(pc.approval_link_problems(link), link)

    def test_added_machines_are_the_ids_not_seen_before(self):
        account = types.SimpleNamespace(machines=lambda: [{'id': 'a'}, {'id': 'b'}])
        self.assertEqual(pc.added_machines(account, {'a'}), [{'id': 'b'}])
        self.assertEqual(pc.added_machines(account, {'a', 'b'}), [])


PENDING = "Browser HTTPS for *.local.example.test isn't set up: the certificate wasn't approved. Everything else works. To enable it, run `pb trust` while at this Mac and approve the prompt."


def report(summary='The machine guard runs this pb\'s version.', status='pass', recovery='', fix=''):
    return {'checks': [{'code': 'machine_guard_version', 'status': status, 'summary': summary, 'recovery': recovery, 'fix': fix}]}


class Trust(unittest.TestCase):
    warned = report(PENDING, 'warning', 'Run `pb trust` and approve the certificate prompt (on a Mac, at its screen).', 'pb trust')

    def test_both_warning_and_naming_pb_trust_passes(self):
        self.assertEqual(pc.trust_verdict(self.warned, PENDING + '\nDaemon: running'), ('pending', []))

    def test_a_trusted_mac_has_nothing_to_judge(self):
        self.assertEqual(pc.trust_verdict(report(), 'Daemon: running'), ('trusted', []))

    def test_one_side_silent_or_not_naming_pb_trust_fails(self):
        self.assertTrue(pc.trust_verdict(self.warned, 'Daemon: running')[1])  # status says nothing
        self.assertTrue(pc.trust_verdict(report(), PENDING)[1])  # doctor says nothing
        self.assertTrue(pc.trust_verdict(report(PENDING, 'pass', 'Run `pb trust`'), PENDING)[1])  # not a warning
        self.assertTrue(pc.trust_verdict(report(PENDING, 'warning', 'Run pb install', 'pb install'), PENDING)[1])
        vague = "Browser HTTPS isn't set up."
        self.assertTrue(pc.trust_verdict(self.warned, vague)[1])  # status does not name pb trust

    def test_pb_trust_help(self):
        self.assertEqual(pc.trust_help_problems(0, 'Set up browser HTTPS for local services'), [])
        self.assertTrue(pc.trust_help_problems(1, 'unknown command "trust"'))
        self.assertTrue(pc.trust_help_problems(0, 'something else'))

    def test_the_row_asks_only_a_mac_and_says_when_it_proves_nothing(self):
        text = source('g27_doctor.py')
        self.assertIn('machine.platform == P.MACOS', text)
        self.assertIn('trust_verdict', text)
        self.assertIn('V.SetupError', text)
        self.assertTrue(any('pb trust' in a for a in meta.load('G-27').asserts))


class FakeContainer:
    pb_path = '/usr/local/bin/pb'

    def __init__(self, code=0):
        self.scripts, self.args, self.code = [], [], code

    def sh(self, script, timeout=60, input=None, env=None):
        self.scripts.append((script, input))
        return types.SimpleNamespace(ok=lambda: None)

    def pb(self, *args, timeout=60, input=None, env=None):
        self.args.append(args)
        return Result(self.code, '{}', '', 0.1, 'pb')


class OnePaste(unittest.TestCase):
    def test_the_token_goes_through_stdin_into_a_private_file_that_is_removed_even_on_failure(self):
        device = FakeContainer(code=1)
        done = pc.one_paste_pair(device, 'TOKEN-VALUE')
        self.assertEqual(done.code, 1)
        write, remove = device.scripts[0], device.scripts[-1]
        self.assertIn('umask 077', write[0])
        self.assertEqual(write[1], 'TOKEN-VALUE')
        self.assertNotIn('TOKEN-VALUE', json.dumps(device.args))
        self.assertTrue(remove[0].startswith('rm -f /root/.pbe2e-onepaste-'))
        self.assertEqual(device.args[0][:2], ('pair', '--enrollment-token-file'))
        self.assertNotIn('--name', device.args[0])  # the host name derives the name


SHARED = {'severity': 'warning', 'code': 'host_keys_shared',
          'title': 'b-1 shares its SSH host keys with a-1 (cloned image)',
          'recovery': 'pb ssh works; to give it its own identity, run ssh-keygen -A on it and restart sshd'}


def snap(*items):
    return {'health': [], 'machines': [{'alias': 'b-1', 'health': list(items)}]}


class SharedKeys(unittest.TestCase):
    def test_the_plain_warning_passes_whichever_machine_shows_it(self):
        self.assertEqual(pc.shared_keys_problems(snap(SHARED), ['a-1', 'b-1']), [])
        self.assertEqual(pc.shared_keys_problems({'health': [SHARED], 'machines': []}, ['a-1']), [])

    def test_no_warning_a_refusal_or_the_wrong_words_fail(self):
        self.assertTrue(pc.shared_keys_problems(snap(), ['a-1']))
        self.assertTrue(pc.shared_keys_problems({}, ['a-1']))
        self.assertTrue(pc.shared_keys_problems(snap({**SHARED, 'severity': 'error'}), ['a-1']))
        self.assertTrue(pc.shared_keys_problems(snap({**SHARED, 'title': 'b-1 cannot use SSH'}), ['a-1']))
        self.assertTrue(pc.shared_keys_problems(snap({**SHARED, 'recovery': 'run pb repair'}), ['a-1']))
        self.assertTrue(pc.shared_keys_problems(snap(SHARED), ['c-9']))  # it names neither machine
        self.assertTrue(pc.shared_keys_problems(snap({**SHARED, 'code': 'ssh_server_unreachable'}), ['a-1']))


class FakeDevice:
    def __init__(self, platform, windows=False):
        self.platform, self.is_windows, self.label, self.calls, self.writes = platform, windows, platform, [], []

    def write(self, path, data):
        self.writes.append(path)

    def sh(self, script, timeout=60, input=None, env=None):
        self.calls.append(script)
        return types.SimpleNamespace(ok=lambda: None)

    def daemon_restart(self):
        self.calls.append('daemon_restart')


class FakeT:
    def __init__(self):
        self.order = []

    def cleanup(self, action, label):
        self.order.append(('cleanup', label))


class HostKeys(unittest.TestCase):
    def test_the_pair_skips_a_windows_end_and_picks_the_first_posix_direction(self):
        a, b, w = FakeDevice('linux'), FakeDevice('macos'), FakeDevice('windows', windows=True)
        self.assertEqual(g13_ssh.shared_keys_pair([(w, a), (a, b), (b, a)]), (a, b))
        self.assertIsNone(g13_ssh.shared_keys_pair([(w, a), (a, w)]))

    def test_the_key_goes_in_per_platform_and_the_restore_is_registered_first(self):
        for platform, sudo, reload in (('linux', 'sudo -n install', 'systemctl reload ssh'), ('macos', 'sudo -n install', 'true'),
                                       ('ubuntu', 'install -m 600', 'kill -HUP')):
            device, t = FakeDevice(platform), FakeT()
            g13_ssh.set_host_key(t, device, 'PRIVATE', 'PUBLIC')
            self.assertEqual(t.order[0][0], 'cleanup', platform)
            script = device.calls[0]
            self.assertIn(sudo, script, platform)
            self.assertIn(reload, script, platform)
            self.assertIn('/etc/ssh/ssh_host_ed25519_key', script)
            self.assertEqual(device.calls[-1], 'daemon_restart')
            self.assertEqual(len(device.writes), 2)
            self.assertNotIn('PRIVATE', ' '.join(device.calls))  # the key travels as file data, never in a script

    @unittest.skipUnless(shutil.which('ssh-keygen'), 'no ssh-keygen on this host')
    def test_the_controller_makes_a_real_host_key_each_time(self):
        first, second = g13_ssh.new_host_key(), g13_ssh.new_host_key()
        self.assertIn('OPENSSH PRIVATE KEY', first[0])
        self.assertTrue(first[1].startswith('ssh-ed25519 '))
        self.assertNotEqual(first, second)

    def test_the_row_runs_the_step_last_and_declares_it(self):
        text = source('g13_ssh.py')
        self.assertIn('shared_keys_problems', text)
        self.assertGreater(text.index('two machines with the same sshd host key'), text.index('trusted once'))
        self.assertTrue(any('host_keys_shared' in a for a in meta.load('G-13').asserts))


class G08(unittest.TestCase):
    def test_the_row_declares_and_runs_the_new_asserts(self):
        test = meta.load('G-08')
        self.assertTrue(any('Add machine dialog refuses a name' in a for a in test.asserts))
        self.assertTrue(any('approval link' in a for a in test.asserts))
        self.assertTrue(any('next free suffix' in a for a in test.asserts))
        text = source('g08_pair.py')
        for needle in ('dialog_problems', 'approval_link_problems', 'name_refusal_problems', 'suffix_problems', 'one_paste_pair'):
            self.assertIn(needle, text)
        self.assertEqual(text.count('t.account()'), 1)  # no second account: the row's own


if __name__ == '__main__':
    unittest.main()
