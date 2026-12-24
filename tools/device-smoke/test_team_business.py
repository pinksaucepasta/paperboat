"""The audit-stream smoke check must prove delivery from its own run."""
import contextlib
import gzip
import io
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

import team_business


class InertStreamControl:
    """Accept setup requests without delivering events; the object store is real files."""

    windows = False
    step = team_business.Check.step

    def __init__(self, root):
        self.a = SimpleNamespace(s3_origin='127.0.0.1:7070', s3_root=str(root),
                                 s3_bucket='audit', s3_region='test-region',
                                 s3_list_cmd='sh -c')
        self.fails = []

    def run(self, *args, **kwargs):
        return 0, '', ''

    def api(self, *args, **kwargs):
        return {'status': 200}


class S3StreamFreshness(unittest.TestCase):
    def test_prior_run_objects_do_not_prove_new_delivery(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            old = root / 'audit/f19/team-team_fixture/2026/11/10/old.ndjson.gz'
            old.parent.mkdir(parents=True)
            with gzip.open(old, 'wt') as output:
                output.write('{"action":"member.role_changed"}\n')
            control = InertStreamControl(root)
            printed = io.StringIO()
            with patch.object(team_business, 'tunnel', return_value=(
                    'https://store.example.test', 'tunnel_fixture')), \
                    patch.object(team_business, 'touch_role'), \
                    patch.object(team_business.time, 'sleep'), \
                    patch.object(team_business, 'wait', side_effect=lambda probe, *args: probe()), \
                    contextlib.redirect_stdout(printed):
                team_business.stream_s3(control, 'team_fixture', 'member_fixture')

            failures = [line for line in printed.getvalue().splitlines()
                        if line.startswith('FAIL ')]
            self.assertEqual(1, len(failures), printed.getvalue())
            self.assertTrue(failures[0].startswith('FAIL events land as gzip NDJSON'),
                            printed.getvalue())


if __name__ == '__main__':
    unittest.main()


class Parts(unittest.TestCase):
    """--parts splits the check: business on any Team-plan team, identity on a team with the SSO and SCIM add-ons."""

    def calls(self, parts, member=''):
        seen = []
        a = SimpleNamespace(parts=parts, team='t1', identity_commands=True, member=member, streaming=False, api='https://x',
                            pb='pb', alias='', peer_cmd='', s3_origin='')
        c = SimpleNamespace(a=a, windows=False, fails=[], run=lambda *x, **k: (0, 'tok', ''),
                            pbj=lambda *x: {'owner_account': 'o', 'members': [{'account_id': 'o', 'active': True},
                                                                              {'account_id': 'm2', 'active': True}]},
                            pb=lambda *x, **k: (0, '', ''), api=lambda *x, **k: {}, step=lambda *x: True)
        with patch.object(team_business, 'roles', lambda c, team: seen.append('roles') or 'm1'), \
                patch.object(team_business, 'identity', lambda c, team: seen.append('identity')), \
                patch.object(team_business, 'identity_commands', lambda c, team, m: seen.append(('commands', m))), \
                patch.object(team_business, 'search', lambda *x: seen.append('search')), \
                patch.object(team_business, 'export', lambda *x: seen.append('export')), \
                patch.object(team_business, 'stream_https', lambda *x: seen.append('https')), \
                contextlib.redirect_stdout(io.StringIO()):
            team_business.run_business(c, a)
        return seen

    def test_identity_runs_only_the_sso_and_scim_parts_with_the_named_member(self):
        self.assertEqual(self.calls('identity', 'm9'), ['identity', ('commands', 'm9')])
        self.assertEqual(self.calls('identity'), ['identity', ('commands', 'm2')])  # the first other active member

    def test_business_skips_them_and_all_keeps_them(self):
        business = self.calls('business')
        self.assertNotIn('identity', business)
        self.assertIn('roles', business)
        self.assertIn('https', business)
        self.assertEqual(self.calls('all')[:3], ['roles', 'identity', ('commands', 'm1')])


class LogLines(unittest.TestCase):
    """The stream's lines say which log they are from (audit | flow); a flow line is a final allowed or denied connection."""
    audit = {'logs': ['audit', 'audit'], 'flows': [], 'events': [['e1', 'member.role_changed', 'success']]}
    both = {'logs': ['audit', 'flow'], 'flows': [['7', 'exec', 'allowed']], 'events': []}

    def test_audit_and_flow_lines_pass(self):
        self.assertTrue(team_business.log_lines_ok([self.audit, self.both]))

    def test_a_line_without_log_fails(self):
        self.assertFalse(team_business.log_lines_ok([{'logs': [None], 'flows': [], 'events': []}]))
        self.assertFalse(team_business.log_lines_ok([]))

    def test_a_flow_without_outcome_fails(self):
        self.assertFalse(team_business.log_lines_ok([{'logs': ['flow'], 'flows': [['7', 'exec', 'pending']], 'events': []}]))
