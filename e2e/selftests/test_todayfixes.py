"""The judges of e2e/fixtures/product_checks.py (what the 2026-12 product fixes say) with real failing cases, and the
rows' wiring to them. Product wording comes from integ/launch-batch."""
import json
import types
import unittest
from pathlib import Path

from e2e.core import meta
from e2e.fixtures import product_checks as pc
from e2e.platforms.base import Result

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
