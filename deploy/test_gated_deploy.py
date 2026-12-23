"""Gated deploy: green keeps, red or a failed deploy rolls back, red before refuses, lock always freed."""
import importlib.util
import json
import sys
import tempfile
import unittest
from unittest import mock
from pathlib import Path
from types import SimpleNamespace

sys.path.insert(0, str(Path(__file__).parent))  # gated-deploy.py imports health_report from its own directory
spec = importlib.util.spec_from_file_location('gated', Path(__file__).with_name('gated-deploy.py'))
gated = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gated)

T0 = 1_800_000_000  # deploy starts here (wall clock seconds)


class Fake:
    """Hosts with server and edge images; the deploy swaps them to new ones, a rollback swaps them back."""

    def __init__(self, after_deploy=(), deploy_rc=0):
        self.clock = T0
        self.images = {'server': 'paperboat-server:1', 'local': ('paperboat-relay:1', 'paperboat-edge:1')}
        self.calls, self.lock, self.deployed = [], None, False
        self.before, self.after = {}, list(after_deploy)  # red direct checks before the deploy, and per round after it (then green)
        self.count = ''  # why the 5xx count is red
        self.since = []
        self.deploy_rc = deploy_rc
        self.rollout_error = ''  # when set, the server rollback command fails with this output
        self.migrated = False  # a post-deployment migration ran: pbh refuses a rollback without --schema-skew-ok
        self.skew = {}  # (commit, context) -> GitHub status state
        self.alerts = []
        self.published = []  # (commit, version) pushed as origin's deployed/<version>
        self.reports = []  # (source, payload) pushed to the admin panel

    def sh(self, target, script, timeout=None):
        self.calls.append((target, script))
        if 'noclobber' in script:
            if self.lock:
                return 1, ''
            self.lock = script
            return 0, ''
        if script.startswith('cat ') and 'deploy.lock' in script:
            return 0, 'W4 other deploy\n'
        if 'rm -f' in script and 'deploy.lock' in script:
            self.lock = None
            return 0, ''
        if 'server/slot' in script:  # gated.SERVER_IMAGE: the serving container's image
            return 0, self.images['server'] + '\n'
        if 'docker ps' in script:
            relay, tunnel = self.images[target]
            return 0, f'paperboat-pbh-x-relay {relay}\npaperboat-pbh-x-edge {tunnel}\n'
        if 'image inspect' in script:
            return 0, ('1' if 'server:1' in script else '2') * 40 + '\n'
        if '--server-image' in script:
            if self.migrated and '--schema-skew-ok' not in script:
                return 3, 'pbh: refused: the database is at migration 9 and a post-deployment migration newer than it has run'
            if self.rollout_error:
                return 1, 'pbh: ' + self.rollout_error
            self.images['server'] = script.split('--server-image ', 1)[1].split()[0]
            return 0, ''
        if 'pbh install' in script:
            parts = script.split()
            self.images[target] = (parts[parts.index('--relay-image') + 1], parts[parts.index('--edge-image') + 1])
            return 0, ''
        raise AssertionError(script)

    def deploy(self):
        self.deployed = True
        self.images = {'server': 'paperboat-server:2', 'local': ('paperboat-relay:1', 'paperboat-edge:2')}
        self.clock += 60
        return self.deploy_rc

    def checks(self):
        return (self.after.pop(0) if self.after else {}) if self.deployed else self.before

    def errors(self, since):
        self.since.append(since)
        return self.count

    def sleep(self, seconds):
        self.clock += seconds


RED = {'relay:eu': 'connection refused'}


def gate(fake, force='', publish=None, commit=('2' * 40,), require_main=lambda c: c):
    args = SimpleNamespace(what='W4 server 2', server_host='root@control', directory='/opt/paperboat',
                           edge=['local'], force=force, commit=list(commit))
    out = []
    g = gated.Gate(args, fake.sh, fake.deploy, fake.checks, fake.errors, wall=lambda: fake.clock,
                   say=out.append, skew_status=lambda c, ctx: fake.skew.get((c, ctx), ''),
                   alert=fake.alerts.append, sleep=fake.sleep, report=lambda *r: fake.reports.append(r), require_main=require_main,
                   publish=publish or (lambda commit, version: fake.published.append((commit, version)) or (True, 'recorded')))
    return g.run(), out


class GatedDeployTest(unittest.TestCase):
    def test_green_after_switch_keeps_the_deploy(self):
        fake = Fake()
        code, out = gate(fake)
        self.assertEqual(code, 0)
        self.assertEqual(fake.images['server'], 'paperboat-server:2')
        self.assertFalse(any('--server-image' in s or 'pbh install' in s for _, s in fake.calls))
        self.assertIsNone(fake.lock)
        self.assertTrue(out[-1].startswith('kept'))
        self.assertEqual([(s, p['rolled_back']) for s, p in fake.reports], [('deploy', False)])  # clears the panel alert

    def test_kept_deploy_records_the_deployed_commit_under_its_version(self):
        fake = Fake()
        fake.images['server'] = 'paperboat-server:2026.11.20.1'
        orig = fake.deploy
        fake.deploy = lambda: (orig(), fake.images.update(server='paperboat-server:2026.11.20.2'))[0]
        self.assertEqual(gate(fake)[0], 0)
        self.assertEqual(fake.published, [('2' * 40, '2026.11.20.2')])

    def test_rolled_back_or_refused_deploys_record_nothing(self):
        fake = Fake([RED])
        gate(fake)
        self.assertEqual(fake.published, [])
        fake = Fake()
        fake.before = RED
        self.assertEqual(gate(fake)[0], 3)
        self.assertEqual(fake.published, [])

    def test_failed_record_is_loud_exit_7_without_a_rollback(self):
        fake = Fake()
        code, out = gate(fake, publish=lambda c, v: (False, 'deployed/2 already exists at abc, not the deployed commit'))
        self.assertEqual(code, 7)
        self.assertEqual(fake.images['server'], 'paperboat-server:2')  # kept
        self.assertFalse(any('--server-image' in s for _, s in fake.calls))
        self.assertEqual(len(fake.alerts), 1)
        self.assertIn('already exists', out[-2])
        self.assertIsNone(fake.lock)

    def test_unnameable_version_or_commit_fails_visibly(self):
        fake = Fake()
        fake.sh_orig = fake.sh
        def sh(target, script, **k):
            return (0, 'paperboat-server@sha256:abc\n') if 'server/slot' in script and fake.deployed else fake.sh_orig(target, script, **k)
        fake.sh = sh
        code, out = gate(fake)
        self.assertEqual((code, fake.published), (7, []))
        self.assertIn('cannot name', out[-2])

    def test_a_check_or_a_server_5xx_red_later_in_the_hold_rolls_back(self):
        fake = Fake([{}, {}, RED])
        code, out = gate(fake)
        self.assertEqual((code, fake.images['server']), (1, 'paperboat-server:1'))
        self.assertTrue(any('rolling back: relay:eu: connection refused' in line for line in out))
        fake = Fake()
        fake.count = 'server 5xx since x: 2'
        code, out = gate(fake)
        self.assertEqual((code, fake.images['server']), (1, 'paperboat-server:1'))
        self.assertTrue(any('rolling back: server 5xx since x: 2' in line for line in out))
        self.assertEqual(fake.since, [gated.iso(T0)])  # counted from before the deploy command

    def test_the_checks_run_for_the_whole_hold(self):
        fake = Fake()
        self.assertEqual(gate(fake)[0], 0)
        self.assertEqual(len(fake.since), gated.HOLD // gated.INTERVAL + 1)

    def test_red_after_switch_rolls_back_server_and_edge_together(self):
        fake = Fake([RED])
        code, out = gate(fake)
        self.assertEqual(code, 1)
        self.assertEqual(fake.images, {'server': 'paperboat-server:1',
                                       'local': ('paperboat-relay:1', 'paperboat-edge:1')})
        rollback = [s for _, s in fake.calls if '--server-image' in s or 'pbh install' in s]
        self.assertEqual(len(rollback), 2)
        (source, early), (_, report) = fake.reports  # the rollback is reported before and after the verdict
        self.assertNotIn('green_after', early)
        self.assertEqual((source, report['rolled_back'], report['green_after'], report['rollback_ok'], report['what']),
                         ('deploy', True, True, True, 'W4 server 2'))
        self.assertIn('relay:eu: connection refused', report['reason'])
        # server first, through pbh, replaced outright (no traffic steps for a rollback)
        self.assertIn('pbh update --server-image paperboat-server:1 --force', rollback[0])
        self.assertIsNone(fake.lock)

    def test_a_server_rollback_that_fails_is_loud_and_exits_2(self):
        # 2026-11-12: a failed server rollback left prod on the failed build; it must be said and exit 2.
        fake = Fake([RED])
        fake.rollout_error = 'the server did not start: Replacement container name already exists'
        code, out = gate(fake)
        self.assertEqual(code, 2)
        self.assertEqual(fake.images['server'], 'paperboat-server:2')  # still on the failed build, said so below
        self.assertTrue(any('rollback: server rollout failed (exit 1)' in line and 'name already exists' in line for line in out))
        self.assertTrue(any('a rollback step failed' in line for line in out))

    def test_red_after_migrations_without_schema_skew_pass_keeps_the_server_and_alerts(self):
        # 2026-11-21 07:54 IST: the rollback put .917 on the migrated schema (503s, edge 401s).
        fake = Fake([RED] * 2)
        fake.migrated = True
        code, out = gate(fake)
        self.assertEqual(code, 6)
        self.assertEqual(fake.images['server'], 'paperboat-server:2')
        self.assertEqual(len(fake.alerts), 1)
        self.assertIn('SERVER KEPT', fake.alerts[0])
        self.assertIn('Roll forward', fake.alerts[0])
        self.assertEqual([(s, p['rolled_back'], p['kept_migrated']) for s, p in fake.reports], [('deploy', False, True)] * 2)
        self.assertTrue(any('roll forward' in line for line in out))
        self.assertIsNone(fake.lock)

    def test_red_after_migrations_with_schema_skew_pass_rolls_back(self):
        fake = Fake([RED])
        fake.migrated = True
        fake.skew[('2' * 40, 'paperboat/schema-skew/' + '1' * 12)] = 'success'
        code, _ = gate(fake)
        self.assertEqual(code, 1)
        self.assertEqual(fake.images['server'], 'paperboat-server:1')
        self.assertEqual(fake.alerts, [])

    def test_rollback_that_stays_red_exits_2(self):
        fake = Fake([RED] * 2)
        self.assertEqual(gate(fake)[0], 2)
        self.assertEqual(fake.images['server'], 'paperboat-server:1')

    def test_failed_deploy_command_rolls_back_without_waiting(self):
        fake = Fake(deploy_rc=1)
        code, out = gate(fake)
        self.assertEqual(code, 1)
        self.assertEqual(fake.images['server'], 'paperboat-server:1')
        self.assertTrue(any('the deploy command failed (exit 1)' in line for line in out))

    def test_red_before_refuses_and_touches_nothing(self):
        fake = Fake()
        fake.before = RED
        code, out = gate(fake)
        self.assertEqual(code, 3)
        self.assertFalse(fake.deployed)
        self.assertEqual(fake.calls, [])
        self.assertIn('relay:eu', out[0])

    def test_red_before_with_force_deploys_and_records_the_reason(self):
        fake = Fake()
        fake.before = RED
        code, out = gate(fake, force='deploying the exec fix')
        self.assertEqual(code, 0)
        self.assertTrue(fake.deployed)
        self.assertIn('forced: deploying the exec fix', next(s for _, s in fake.calls if 'noclobber' in s))

    def test_held_lock_refuses_without_deploying_or_freeing_it(self):
        fake = Fake()
        fake.lock = 'someone'
        code, out = gate(fake)
        self.assertEqual(code, 4)
        self.assertFalse(fake.deployed)
        self.assertEqual(fake.lock, 'someone')
        self.assertIn('W4 other deploy', out[0])

    def test_unreadable_images_free_the_lock(self):
        fake = Fake()
        fake.images['local'] = ('', '')
        fake.sh_orig = fake.sh
        fake.sh = lambda t, s, **k: (0, '') if 'docker ps' in s else fake.sh_orig(t, s, **k)
        with self.assertRaises(RuntimeError):
            gate(fake)
        self.assertIsNone(fake.lock)
        self.assertFalse(fake.deployed)

    def test_a_commit_off_main_is_refused_before_prod_or_the_lock(self):
        fake = Fake()

        def off_main(commit):
            if commit == '3' * 40:
                raise gated.main_commit.NotOnMain(f'{commit[:12]} is not on origin/main')
        code, out = gate(fake, force='reason', commit=('2' * 40, '3' * 40), require_main=off_main)
        self.assertEqual((code, fake.calls, fake.deployed), (8, [], False))
        self.assertIn('not on origin/main', out[0])

    def test_a_switched_image_that_is_not_a_declared_commit_is_rolled_back(self):
        # The checks would be green: only the revision label says the image is not what was declared.
        fake = Fake()
        code, out = gate(fake, commit=('4' * 40,))
        self.assertEqual(code, 1)
        self.assertEqual(fake.images, {'server': 'paperboat-server:1', 'local': ('paperboat-relay:1', 'paperboat-edge:1')})
        self.assertEqual(fake.published, [])
        reason = next(line for line in out if line.startswith('rolling back'))
        self.assertIn('paperboat-server:2, built from ' + '2' * 40, reason)

    def test_an_edge_only_switch_is_checked_with_sudo_and_an_unreadable_revision_holds_without_rollback(self):
        fake = Fake()
        deploy, sh = fake.deploy, fake.sh
        fake.deploy = lambda: (deploy(), fake.images.update(server='paperboat-server:1'))[0]
        fake.sh = lambda t, s, **k: (fake.calls.append((t, s)) or (0, '\n')) if 'image inspect' in s else sh(t, s, **k)
        code, out = gate(fake)
        self.assertEqual(code, 9)
        self.assertEqual(fake.images['local'], ('paperboat-relay:1', 'paperboat-edge:2'))  # not rolled back
        self.assertTrue(any(t == 'local' and s.startswith('sudo -n docker image inspect') for t, s in fake.calls))
        self.assertEqual(sum('image inspect' in s for _, s in fake.calls), gated.LABEL_TRIES)
        self.assertFalse(any('pbh install' in s or '--server-image' in s for _, s in fake.calls))
        self.assertTrue(any(line.startswith('DEPLOY HELD') for line in out))
        self.assertEqual(len(fake.alerts), 1)
        self.assertEqual(fake.lock, None)

    def test_a_label_read_that_fails_once_is_retried_and_a_declared_label_keeps(self):
        fake, failures = Fake(), [1]
        sh = fake.sh
        fake.sh = lambda t, s, **k: (failures.pop(), 'ssh: connection reset') if 'image inspect' in s and failures else sh(t, s, **k)
        code, out = gate(fake)
        self.assertEqual(code, 0)
        self.assertEqual(fake.images['server'], 'paperboat-server:2')

    def test_a_docker_ps_gap_after_the_switch_is_retried_not_rolled_back(self):
        fake, gaps = Fake(), [1]
        sh = fake.sh
        fake.sh = lambda t, s, **k: (gaps.pop(), '') if 'docker ps' in s and fake.deployed and gaps else sh(t, s, **k)
        code, out = gate(fake)
        self.assertEqual(code, 0)
        self.assertFalse(any('pbh install' in s for _, s in fake.calls))

    def test_parse_edge(self):
        self.assertEqual(gated.parse_edge('paperboat-pbh-1-relay r:1\npaperboat-pbh-1-edge t:2\nother x\n'),
                         {'relay': 'r:1', 'edge': 't:2'})

class PublishDeployed(unittest.TestCase):
    """publish_deployed with git mocked: new branch only, same commit skips, a different commit fails, never forced."""
    C, OTHER = 'a' * 40, 'b' * 40

    def run_git(self, remote_output, push_rc=0):
        calls = []
        def fake_run(cmd, **kw):
            calls.append(cmd)
            if cmd[1] == 'ls-remote':
                return SimpleNamespace(returncode=0, stdout=remote_output, stderr='')
            return SimpleNamespace(returncode=push_rc, stdout='', stderr='rejected' if push_rc else '')
        with mock.patch.object(gated.subprocess, 'run', fake_run):
            return gated.publish_deployed(self.C, '2026.11.20.1'), calls

    def test_new_branch_is_pushed_without_force(self):
        (ok, _), calls = self.run_git('')
        self.assertTrue(ok)
        self.assertEqual(calls[-1], ['git', 'push', 'origin', f'{self.C}:refs/heads/deployed/2026.11.20.1'])
        self.assertFalse(any('force' in a or a.startswith('+') or a.startswith('-f') for c in calls for a in c))

    def test_same_commit_is_skipped(self):
        (ok, message), calls = self.run_git(f'{self.C}\trefs/heads/deployed/2026.11.20.1\n')
        self.assertTrue(ok)
        self.assertIn('already at', message)
        self.assertEqual([c[1] for c in calls], ['ls-remote'])

    def test_different_commit_fails_and_is_not_pushed(self):
        (ok, message), calls = self.run_git(f'{self.OTHER}\trefs/heads/deployed/2026.11.20.1\n')
        self.assertFalse(ok)
        self.assertIn('already exists', message)
        self.assertEqual([c[1] for c in calls], ['ls-remote'])

    def test_rejected_push_fails(self):
        (ok, message), _ = self.run_git('', push_rc=1)
        self.assertFalse(ok)
        self.assertIn('git push failed', message)


if __name__ == '__main__':
    unittest.main()
