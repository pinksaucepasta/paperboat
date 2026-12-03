"""G-46 (control plane unreachable on the cell's own hosts): the wrapper around the outage smoke files. Result
mapping, the loopback token server, the cut script, the smoke's exit/receipt handling run for real against fake smoke
scripts, and the row's flows with fake devices: which script gets which arguments and environment, and that a raw Go
error or a late recovery fails a step."""
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
from types import SimpleNamespace
from unittest import mock

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.core.context import T
from e2e.fixtures import smoke_g46 as S
from e2e.suites.golden import g46_outages as g46

RAW = ('Post "https://api.example.test/v1/machine-enrollments": dial tcp 192.0.2.7:443: i/o timeout')
CLEAR = 'Control plane is unavailable. Check network access and Paperboat authentication.'


def cell(case, broken=''):
    directory = tempfile.TemporaryDirectory()
    case.addCleanup(directory.cleanup)
    test = meta.load('G-46')
    return T(test, P.LINUX, 'run', 1, Path(directory.name), broken=broken)


class Registration(unittest.TestCase):
    def test_registered_on_the_three_hosts_with_two_switches(self):
        test = meta.load('G-46')
        self.assertEqual(tuple(test.platforms), (P.LINUX, P.MACOS, P.WINDOWS))
        self.assertEqual(set(test.breaks), {'plane-not-cut', 'restore-late'})
        self.assertIn('G-46', meta.IDS)
        self.assertLessEqual(test.timeout, 3600)
        self.assertEqual(test.needs, ('account', 'devices:2'))


class Messages(unittest.TestCase):
    def test_a_go_transport_error_is_never_a_clear_failure(self):
        for text in (RAW, 'panic: runtime error: nil pointer', 'goroutine 1 [running]:', 'Get "https://x/y": EOF',
                     'read tcp 1.2.3.4:5->6.7.8.9:443: connection reset', 'context deadline exceeded'):
            ok, why = S.clear_failure(1, text + '\n' + CLEAR)
            self.assertFalse(ok, text)
            self.assertIn('Go error', why)

    def test_a_message_in_words_passes_and_success_does_not(self):
        self.assertEqual(S.clear_failure(1, CLEAR), (True, ''))
        self.assertEqual(S.clear_failure(1, 'Could not reach Paperboat. Check your network.'), (True, ''))
        self.assertFalse(S.clear_failure(0, CLEAR)[0])
        ok, why = S.clear_failure(1, 'failed')
        self.assertFalse(ok)
        self.assertIn('names the control plane', why)


class Receipts(unittest.TestCase):
    def test_both_receipt_shapes_and_a_broken_file(self):
        with tempfile.TemporaryDirectory() as directory:
            Path(directory, 'a.json').write_text(json.dumps({'checks': [
                {'check': 'baseline', 'status': 'PASS', 'detail': 'ok'}, {'check': 'outage', 'status': 'FAIL', 'detail': 'x'}]}))
            Path(directory, 'b.json').write_text(json.dumps({'check': 'update-outage', 'status': 'PASS', 'dark_window_s': 3.7}))
            Path(directory, 'c.json').write_text('not json')
            found = S.receipts(directory)
        self.assertEqual([(c['check'], c['status']) for c in found],
                         [('baseline', 'PASS'), ('outage', 'FAIL'), ('update-outage', 'PASS'), ('c.json', 'FAIL')])
        self.assertIn('3.7', found[2]['detail'])


class Mapping(unittest.TestCase):
    def test_one_independent_step_per_check_and_a_fail_fails_the_cell(self):
        t = cell(self)
        S.assert_checks(t, 'drill', 1, [{'check': 'a', 'status': 'PASS', 'detail': ''},
                                        {'check': 'b', 'status': 'FAIL', 'detail': 'long exec died'}], '')
        self.assertEqual([f['step'] for f in t.failed_steps], ['drill: b'])
        self.assertIn('long exec died', t.failed_steps[0]['reason'])
        self.assertEqual(t.steps, ['drill: b'])

    def test_a_script_that_wrote_nothing_is_a_failed_step_with_its_output(self):
        t = cell(self)
        S.assert_checks(t, 'drill', 2, [], 'Traceback: ssh: connect failed')
        self.assertEqual(len(t.failed_steps), 1)
        self.assertIn('ssh: connect failed', t.failed_steps[0]['reason'])

    def test_all_pass_but_a_bad_exit_code_still_fails(self):
        t = cell(self)
        S.assert_checks(t, 'drill', 1, [{'check': 'a', 'status': 'PASS', 'detail': ''}], 'tail')
        self.assertEqual([f['step'] for f in t.failed_steps], ['drill: exit code'])


class FakeSmoke(unittest.TestCase):
    """S.run for real: a fake script in a fake tools directory, its environment and receipt directory."""

    def test_the_script_gets_a_private_results_dir_and_its_receipt_is_read(self):
        scripts = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, scripts)
        (scripts / 'fake.py').write_text(
            'import json, os, sys\n'
            'open(os.path.join(os.environ["SMOKE_RESULTS_DIR"], "r.json"), "w").write(json.dumps({"checks": '
            '[{"check": "c1", "status": "FAIL", "detail": os.environ["OUTAGE_L"] + " " + sys.argv[1]}]}))\n'
            'sys.exit(1)\n')
        t = cell(self)
        results = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, results)
        with mock.patch.object(config, 'DEVICE_SMOKE', scripts):
            code, checks, _ = S.run(t, 'fake.py', ['drill'], results / 'd', {'OUTAGE_L': 'left'}, 60)
        self.assertEqual((code, [(c['check'], c['status'], c['detail']) for c in checks]), (1, [('c1', 'FAIL', 'left drill')]))

    def test_a_script_can_import_its_sibling_module(self):
        scripts = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, scripts)
        (scripts / 'sibling.py').write_text('X = 7\n')
        (scripts / 'fake.py').write_text('import sys\nfrom sibling import X\nsys.exit(X)\n')
        with mock.patch.object(config, 'DEVICE_SMOKE', scripts):
            code, _, _ = S.run(cell(self), 'fake.py', ['drill'], tempfile.mkdtemp(), None, 60)
        self.assertEqual(code, 7)

    def test_a_script_that_never_ends_is_a_failed_check_not_a_hang(self):
        scripts = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, scripts)
        (scripts / 'slow.py').write_text('import time\ntime.sleep(30)\n')
        with mock.patch.object(config, 'DEVICE_SMOKE', scripts), self.assertRaises(V.CheckFailed):
            S.run(cell(self), 'slow.py', ['drill'], tempfile.mkdtemp(), None, 1)


class Tokens(unittest.TestCase):
    @unittest.skipUnless(shutil.which('curl'), 'curl')
    def test_the_setup_scripts_command_gets_each_name_once_and_nothing_else(self):
        minted = iter(['tok-one', 'tok-two'])
        with S.TokenServer(lambda: next(minted), ('left', 'right')) as server:
            command = server.command()
            self.assertNotIn('tok-', command)

            def ask(name):
                done = subprocess.run(['sh', '-c', f'{command} {name}'], capture_output=True, text=True, timeout=60)
                return done.returncode, done.stdout
            self.assertEqual(ask('left'), (0, 'tok-one'))
            self.assertNotEqual(ask('left')[0], 0)  # one use
            self.assertNotEqual(ask('stranger')[0], 0)
            self.assertEqual(ask('right'), (0, 'tok-two'))

    @unittest.skipUnless(shutil.which('curl'), 'curl')
    def test_a_failing_mint_hands_out_nothing(self):
        def mint():
            raise V.CheckFailed('api down')
        with S.TokenServer(mint, ('left',)) as server:
            done = subprocess.run(['sh', '-c', f'{server.command()} left'], capture_output=True, text=True, timeout=60)
        self.assertNotEqual(done.returncode, 0)
        self.assertEqual(done.stdout, '')


class Cut(unittest.TestCase):
    def test_exact_addresses_port_and_a_timer_that_lifts_it(self):
        script = S.cut_script(['203.0.113.5', '203.0.113.6'], 443, 900)
        for part in ('-d $ip --dport 443 -j DROP', 'sleep 900', 'echo CUT', 'for ip in 203.0.113.5 203.0.113.6'):
            self.assertIn(part, script)
        self.assertNotIn('-F', script)  # nothing is flushed
        # the timer's script is single-quoted: a double-quoted $ip would be expanded early and lift only the last address
        self.assertIn("nohup sh -c 'sleep 900; for ip in 203.0.113.5 203.0.113.6; do while iptables -D OUTPUT -p tcp -d $ip", script)
        lift = S.cut_script(['203.0.113.5'], 443, 0, lift_only=True)
        self.assertIn('iptables -D OUTPUT -p tcp -d $ip --dport 443 -j DROP', lift)
        self.assertNotIn('-I OUTPUT', lift)

    def test_sabotage_cuts_an_address_nothing_uses(self):
        self.assertEqual(S.sandbox_ips(['203.0.113.5', '203.0.113.6'], False), '203.0.113.5,203.0.113.6')
        self.assertEqual(S.sandbox_ips(['203.0.113.5'], True), '192.0.2.1')


def is_lift(script):
    """The script that gives the route back (the cut script only carries the same words inside its timer)."""
    return 'while iptables -D' in script and 'echo CUT' not in script


class Subject:
    """A Linux machine: pb answers from a script of (code, text) per `pb <first words>`; the sh calls are recorded."""

    label = 'subject-fake'

    def __init__(self, answers):
        self.answers, self.calls, self.scripts = answers, [], []

    def pb(self, *args, timeout=0):
        line = ' '.join(args)
        self.calls.append(line)
        lifted = any(is_lift(script) for script in self.scripts)
        if line == 'status' and 'status' in self.answers:  # what the machine says: cut until the route is given back
            return SimpleNamespace(code=0, stderr='', stdout='Daemon: ready' if lifted else self.answers['status'][1])
        for key, (code, text) in self.answers.items():
            if line.startswith(key):
                return SimpleNamespace(code=code, stdout=text, stderr='')
        return SimpleNamespace(code=0, stdout=args[-1] if args[0] == 'exec' else 'Daemon: ready', stderr='')

    def sh(self, script, timeout=0):
        self.scripts.append(script)
        return SimpleNamespace(code=0, stdout='CUT', stderr='', output='CUT', ok=lambda: None)


def quick_wait(self, probe, timeout, what, interval=1.0, error=V.CheckFailed):
    try:
        return probe()
    except AssertionError as problem:
        raise error(f'{what}: {problem}') from None


class CutSubject(unittest.TestCase):
    def run_cut(self, answers, late=False, broken=False):
        t = cell(self)
        subject = Subject(answers)
        with mock.patch.object(T, 'wait_until', quick_wait):
            g46.cut_subject(t, subject, ['203.0.113.5'], 443, late, broken)
        return t, subject

    def test_clear_failure_and_a_working_exec_pass(self):
        t, subject = self.run_cut({'status': (0, 'Control plane is unavailable\nDaemon: ready'),
                                      'machine add': (1, CLEAR)})
        self.assertEqual(t.failed_steps, [])
        lifted = [s for s in subject.scripts if is_lift(s)]
        self.assertEqual(len(lifted), 1, 'the route is given back before the recovery bound is judged')

    def test_a_go_error_from_the_failed_action_fails_that_step_only(self):
        t, _ = self.run_cut({'status': (0, 'Control plane is unavailable\nDaemon: ready'), 'machine add': (1, RAW)})
        self.assertEqual([f['step'] for f in t.failed_steps],
                         ['during the cut a control-plane action fails in words, not as a Go error'])

    def test_an_action_that_succeeds_during_the_cut_fails(self):
        t, _ = self.run_cut({'status': (0, 'Control plane is unavailable\nDaemon: ready'), 'machine add': (0, '{"ok":true}')})
        self.assertEqual(len(t.failed_steps), 1)
        self.assertIn('succeeded', t.failed_steps[0]['reason'])

    def test_a_status_that_never_says_so_fails_when_nothing_was_cut(self):
        t, _ = self.run_cut({'status': (0, 'Daemon: ready'), 'machine add': (1, CLEAR)})
        self.assertEqual(len(t.failed_steps), 1)
        self.assertIn('unavailable control plane', t.failed_steps[0]['reason'])

    def test_a_late_restore_fails_the_recovery_bound(self):
        t, subject = self.run_cut({'status': (0, 'Control plane is unavailable\nDaemon: ready'), 'machine add': (1, CLEAR)},
                                     late=True)
        self.assertEqual([f['step'] for f in t.failed_steps],
                         [f'within {g46.RECOVERY_BOUND} s of the cut ending pb status is healthy and a new exec runs'])
        self.assertEqual([s for s in subject.scripts if is_lift(s)], [], 'only the cleanup lifts it')
        t.run_cleanups()
        self.assertEqual(len([s for s in subject.scripts if is_lift(s)]), 1)


class Flows(unittest.TestCase):
    """device_flow with fake devices: the phases, in order, with the arguments and environment each script needs."""

    def run_flow(self, platform, broken=False):
        t = cell(self)
        calls = []

        def fake_run(t_, script, arguments, directory, env=None, timeout=0):
            calls.append((script, arguments, dict(env or {})))
            return 0, [{'check': 'c', 'status': 'PASS', 'detail': ''}], ''
        host = SimpleNamespace(host=SimpleNamespace(alias='pool-linux-1'), sh=lambda *a, **k: SimpleNamespace(ok=lambda: None))
        subject = SimpleNamespace(platform=platform, host=SimpleNamespace(alias='pool-sub-1'), name='sub-name', exe=lambda: 'C:\\pb.exe',
                                  stage_build=lambda *a, **k: 'C:\\staged.exe', sh=lambda *a, **k: SimpleNamespace(ok=lambda: None))
        account = SimpleNamespace(enrollment_token=lambda: 'tok')
        shared = SimpleNamespace(work=Path(t.dir) / 'smoke', api_host='api.example.test', port=443, ips=['203.0.113.5'], binary='/b/pb')
        with mock.patch.object(S, 'run', fake_run), mock.patch.object(g46, 'pair_container'), \
                mock.patch('e2e.fixtures.build.manifest', return_value='m'), \
                mock.patch.object(config, 'api_url', return_value='https://api.example.test'):
            g46.device_flow(t, account, host, subject, shared, {'plane-not-cut': broken, 'restore-late': False})
        return t, calls

    def test_windows_phases_environment_and_target(self):
        t, calls = self.run_flow(P.WINDOWS)
        self.assertEqual([(c[0], c[1][0]) for c in calls],
                         [('control_outage_windows.py', 'drill'), ('control_outage_windows.py', 'revoke'),
                          ('control_outage_windows.py', 'revoked'), ('update_outage.py', '--host')])
        env = calls[0][2]
        self.assertEqual((env['SMOKE_WINDOWS_SSH'], env['SMOKE_WINDOWS_PASSWORD'], env['OUTAGE_WINDOWS_NAME'], env['PB_SMOKE_WINDOWS_PB']),
                         ('pool-sub-1', '', 'sub-name', 'C:\\pb.exe'))
        self.assertNotEqual(env['OUTAGE_L'], env['OUTAGE_R'])
        self.assertIn('--server', calls[0][1])
        self.assertIn('https://api.example.test', calls[0][1])
        self.assertEqual(calls[3][1][calls[3][1].index('--target-windows') + 1], 'C:\\staged.exe')
        self.assertEqual(calls[3][1][calls[3][1].index('--probe-ct') + 1], env['OUTAGE_L'])
        self.assertEqual(t.failed_steps, [])

    def test_mac_names_the_mac_and_never_sets_windows_variables(self):
        _, calls = self.run_flow(P.MACOS)
        self.assertEqual({c[0] for c in calls[:3]}, {'control_outage_mac.py'})
        arguments = calls[0][1]
        self.assertEqual((arguments[arguments.index('--mac') + 1], arguments[arguments.index('--name') + 1]), ('pool-sub-1', 'sub-name'))
        self.assertFalse(any(key.startswith('SMOKE_WINDOWS') for key in calls[0][2]))
        self.assertNotIn('--target-windows', calls[3][1])

    def test_sabotage_points_the_cut_at_a_server_that_is_not_the_api(self):
        _, calls = self.run_flow(P.MACOS, broken=True)
        self.assertIn('http://localhost', calls[0][1])
        self.assertNotIn('https://api.example.test', calls[0][1])


class LinuxFlow(unittest.TestCase):
    def test_setup_drill_subject_cut_and_update_in_that_order(self):
        t = cell(self)
        calls = []

        def fake_run(t_, script, arguments, directory, env=None, timeout=0):
            calls.append((script, arguments[0], arguments))
            if arguments[0] == 'setup':
                Path(env['CONTROL_OUTAGE_STATE']).write_text('{}')
            return 0, [{'check': 'c', 'status': 'PASS', 'detail': ''}], ''
        host = SimpleNamespace(host=SimpleNamespace(alias='pool-linux-1'))
        shared = SimpleNamespace(work=Path(t.dir) / 'smoke', api_host='api.example.test', port=443, ips=['203.0.113.5', '203.0.113.6'],
                                 binary='/b/pb')
        shared.work.mkdir()
        account = SimpleNamespace(enrollment_token=lambda: 'tok')
        with mock.patch.object(S, 'run', fake_run), mock.patch.object(g46, 'cut_subject') as cut, \
                mock.patch.object(T, 'wait_until', quick_wait):
            g46.linux_flow(t, account, host, Subject({}), shared, {'plane-not-cut': False, 'restore-late': False})
            t.run_cleanups()
        self.assertEqual([c[:2] for c in calls], [('control_outage.py', 'setup'), ('control_outage.py', 'drill'),
                                                  ('update_outage.py', '--host'), ('control_outage.py', 'cleanup')])
        drill = calls[1][2]
        self.assertEqual(drill[drill.index('--api-ip') + 1], '203.0.113.5,203.0.113.6')
        self.assertEqual(drill[drill.index('--outage-seconds') + 1], str(g46.OUTAGE_SECONDS))
        self.assertEqual(cut.call_count, 1)
        self.assertEqual(t.failed_steps, [])
        self.assertFalse((shared.work / 'state.json').exists())

    def test_a_setup_that_leaves_no_state_is_setup_fail(self):
        t = cell(self)
        ran = []
        host = SimpleNamespace(host=SimpleNamespace(alias='pool-linux-1'),
                               sh=lambda script, **k: ran.append(script) or SimpleNamespace(ok=lambda: None))
        shared = SimpleNamespace(work=Path(t.dir) / 'smoke', api_host='h', port=443, ips=['203.0.113.5'], binary='/b/pb')
        with mock.patch.object(S, 'run', return_value=(1, [], 'ssh failed')):
            with self.assertRaises(V.SetupError):
                g46.linux_flow(t, SimpleNamespace(enrollment_token=lambda: 't'), host, Subject({}), shared,
                               {'plane-not-cut': False, 'restore-late': False})
        t.run_cleanups()  # no state file: the containers a half-done setup made are still removed
        self.assertIn('sudo -n docker rm -f rel-sco-a rel-sco-b rel-sco-r', ran)


class Resolve(unittest.TestCase):
    def test_addresses_come_from_the_hosts_resolver_and_nothing_else(self):
        host = mock.Mock()
        host.sh.return_value = SimpleNamespace(code=0, stdout='203.0.113.5\n203.0.113.6\n', output='')
        self.assertEqual(g46.api_addresses(host, 'api.example.test'), ['203.0.113.5', '203.0.113.6'])
        host.sh.return_value = SimpleNamespace(code=2, stdout='', output='no such host')
        with self.assertRaises(V.SetupError):
            g46.api_addresses(host, 'api.example.test')


if __name__ == '__main__':
    unittest.main()
