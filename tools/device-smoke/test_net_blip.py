"""net_blip.py: the row cuts the CLIENT, and waits for doctor to stop saying healthy up to a deadline."""
import contextlib
import io
import json
import os
import subprocess
import sys
import unittest
import unittest.mock
from pathlib import PurePath
from unittest.mock import MagicMock, patch

import net_blip
import winhost


class Clock:
    def __init__(self):
        self.now = 1000.0

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class NetBlipTests(unittest.TestCase):
    def doctor(self, clock, flips_at):
        """A doctor that takes 5 s per run and reports unhealthy from `flips_at` seconds on."""
        start = clock.now

        def answer():
            began = clock.now - start
            clock.now += 5
            return ('unhealthy', ['authentication=fail']) if began >= flips_at else ('healthy', [])
        return answer

    def test_doctor_is_polled_until_it_stops_saying_healthy(self):
        clock = Clock()
        with patch.object(net_blip, 'time', clock), patch.object(net_blip, 'doctor_report', self.doctor(clock, 150)):
            overall, at, samples = net_blip.doctor_flip(clock.now, 180)
        self.assertEqual(('unhealthy', 155.0), (overall, at))  # healthy at 90 s is not the verdict
        self.assertEqual([[5.0, 'healthy', []], [155.0, 'unhealthy', ['authentication=fail']]], [samples[0], samples[-1]])

    def test_doctor_healthy_past_the_deadline_never_flips(self):
        clock = Clock()
        with patch.object(net_blip, 'time', clock), patch.object(net_blip, 'doctor_report', self.doctor(clock, 181)):
            overall, at, _ = net_blip.doctor_flip(clock.now, 180)
        self.assertEqual(('healthy', None), (overall, at))

    def test_an_answer_long_after_the_deadline_is_not_a_flip(self):
        for took, flipped in ((25, 200.0), (100, None)):  # started at 175 s
            clock = Clock()
            def slow(clock=clock, took=took):
                clock.now += took
                return 'unhealthy', []
            started = clock.now - 175
            with self.subTest(took=took), patch.object(net_blip, 'time', clock), patch.object(net_blip, 'doctor_report', slow):
                self.assertEqual(flipped, net_blip.doctor_flip(started, 180)[1])

    def test_a_doctor_that_gives_no_report_is_not_a_flip(self):
        for failure in (subprocess.TimeoutExpired('pb', 120), None):
            with self.subTest(failure), patch.object(net_blip.winhost, 'run_pb', side_effect=failure,
                                                      return_value=subprocess.CompletedProcess([], 1, b'no daemon', b'')):
                self.assertEqual(('', []), net_blip.doctor_report())
        clock = Clock()
        with patch.object(net_blip, 'time', clock), patch.object(net_blip, 'doctor_report', lambda: ('', [])):
            self.assertIsNone(net_blip.doctor_flip(clock.now, 180)[1])

    def row(self, device, proof_error=None, flips_at=150, unix_proof=None, streams=2):
        clock, events = Clock(), []
        cut = MagicMock()
        cut.release.side_effect = lambda: events.append('release')
        cut.proof.side_effect = proof_error or (lambda: 'sent=0 captured=40 dropped=9')
        if device:
            device.cut_client.side_effect = lambda seconds: events.append('cut client %d' % seconds) or cut
            device.ps.return_value = (0, '2026-01-01T00:00:00Z')
        down = lambda: 'release' not in events and 'release peer' not in events
        out = io.StringIO()

        def lift(block):
            events.append('release')
            if isinstance(unix_proof, Exception):
                raise unix_proof
            return unix_proof
        with patch.object(net_blip, 'time', clock), patch.object(net_blip.network_drop, 'DEVICE', device), \
                patch.object(winhost, 'PEER_CUT', ['host_cut.sh', 'peer', '1001']), \
                patch.object(winhost, 'peer_cut', side_effect=AssertionError('the row must not cut the peer') if device else None), \
                patch.object(net_blip.network_drop, 'cut', side_effect=lambda s, helper=(): events.append('cut local %d' % s) or ('block', None)), \
                patch.object(net_blip.network_drop, 'release', side_effect=lift), \
                patch.object(net_blip.network_drop, 'join_cgroup', side_effect=lambda: events.append('join cgroup')), \
                patch.object(net_blip.network_drop, 'sudo', return_value=subprocess.CompletedProcess([], 0, '', '')), \
                patch.object(net_blip, 'exec_ok', lambda target, timeout=25: 'release' in events or not any(e.startswith('cut') for e in events)), \
                patch.object(net_blip, 'doctor_report', self.doctor(clock, flips_at)), \
                patch.object(net_blip, 'attach', lambda target, name: clock.now), \
                patch.object(net_blip, 'peer_streams_since', lambda moment: streams), \
                patch.object(net_blip, 'cleanup'), patch.object(sys, 'argv', ['net_blip.py', 'peer-1']), \
                contextlib.redirect_stdout(out):
            code = net_blip.main()
        return code, json.loads(out.getvalue()), events

    def test_a_windows_client_is_cut_itself_even_with_a_peer_cut_configured(self):
        code, report, events = self.row(MagicMock())
        self.assertEqual((0, 'PASS'), (code, report['status']), report)
        self.assertEqual(['join cgroup', 'cut client 480', 'release'], events)
        self.assertEqual('sent=0 captured=40 dropped=9', report['cut'])
        self.assertEqual(155.0, report['doctor_flipped_after_s'])

    def test_a_windows_cut_that_blocked_nothing_fails_the_row(self):
        code, report, _ = self.row(MagicMock(), proof_error=RuntimeError('not cut: sent=4 captured=40 dropped=9'))
        self.assertEqual((1, 'FAIL', None), (code, report['status'], report['cut']))
        self.assertIn('not cut', report['error'])

    def test_the_mac_helper_runs_as_this_user_with_the_egid_the_pf_cut_lets_through(self):
        args = unittest.mock.Mock(refusal_helper='/work/net-blip-refusal')
        with patch.object(net_blip.network_drop, 'DEVICE', None), patch.object(net_blip.network_drop, 'DARWIN', True), \
                patch.object(net_blip.subprocess, 'run') as run:
            net_blip.helper_run(args, '--show')
        argv = run.call_args[0][0]
        self.assertEqual(['sudo', '-n', 'env'], argv[:3])
        self.assertEqual([net_blip.DROP_TO_HELPER, str(os.getuid()), str(net_blip.network_drop.HELPER_GID), '/work/net-blip-refusal', '--show'],
                         argv[argv.index('-c') + 1:])

    def test_the_mac_api_cut_is_lifted_through_its_pf_anchor_and_a_linux_one_through_its_table(self):
        with patch.object(net_blip.network_drop, 'pf_release') as pf, patch.object(net_blip.network_drop, 'unit_cut') as unit:
            net_blip.ApiCut(('token', 'failsafe')).release()
            pf.assert_called_once_with(('token', 'failsafe'))
            net_blip.ApiCut().release()
            unit.assert_called_once_with('remove')

    def test_a_unix_client_keeps_its_own_cut_and_the_same_deadline(self):
        code, report, events = self.row(None)
        self.assertEqual((0, 'PASS'), (code, report['status']), report)
        self.assertEqual(['join cgroup', 'cut local 480', 'release'], events)  # the cgroup before the first pb and the cut
        self.assertNotIn('cut', report)
        code, report, _ = self.row(None, flips_at=10_000)
        self.assertEqual((1, 'FAIL', None), (code, report['status'], report['doctor_flipped_after_s']))

    def test_a_unix_cut_reports_its_proof_and_one_that_did_not_hold_fails_the_row(self):
        code, report, _ = self.row(None, unix_proof='cut of uid 1001: sent=0 dropped=40')
        self.assertEqual((0, 'cut of uid 1001: sent=0 dropped=40'), (code, report['cut']), report)
        code, report, events = self.row(None, unix_proof=RuntimeError('not cut: sent=4 dropped=0'))
        self.assertEqual((1, 'FAIL', None), (code, report['status'], report['cut']), report)
        self.assertIn('not cut', report['error'])
        self.assertEqual(1, events.count('release'))  # already lifted: not lifted a second time

    def test_a_blip_without_a_peer_stream_opened_after_the_network_returned_fails_the_row(self):
        code, report, _ = self.row(None, streams=0)
        self.assertEqual((1, 'FAIL', 0), (code, report['status'], report['peer_streams_after']), report)
        code, report, _ = self.row(None)
        self.assertEqual((0, 2), (code, report['peer_streams_after']), report)

    def test_only_successful_peer_stream_events_count(self):
        events = [{'category': 'stream_open', 'code': 'peer_stream_opened', 'fields': {'outcome': 'success'}},
                  {'category': 'stream_open', 'code': 'peer_stream_opened', 'fields': {'outcome': 'failed'}},
                  {'category': 'peer_stream', 'code': 'upgraded'}]
        with patch.object(net_blip, 'events_since', return_value=events) as read:
            self.assertEqual(1, net_blip.peer_streams_since('t'))
        read.assert_called_once_with('t', 'peer_stream_opened')

    def test_the_refusal_fence_is_counted_from_the_typed_admission_events(self):
        def event(code, severity, category='peer_transport'):
            return {'at': 't', 'category': category, 'code': code, 'severity': severity, 'fields': {'generation': '7'}}
        events = [event('relay_admission_denied', 'warning'), event('relay_admission_restored', 'info'),
                  event('relay_admission_denied', 'warning', category='logging')]
        with patch.object(net_blip, 'events_since', return_value=events) as read:
            found = net_blip.fence_events('2026-01-01T00:00:00Z')
        self.assertEqual((1, 1), (found['entered'], found['cleared']))
        read.assert_called_once_with('2026-01-01T00:00:00Z', 'relay_admission_')
        with patch.object(net_blip, 'events_since', return_value=[]):
            self.assertEqual((0, 0), tuple(net_blip.fence_events('x')[k] for k in ('entered', 'cleared')))

    def test_events_older_than_the_cut_are_not_counted(self):
        old = json.dumps({'at': '2025-12-31T23:59:59Z', 'code': 'a'})
        new = json.dumps({'at': '2026-01-01T00:00:01Z', 'code': 'b'})
        read = subprocess.CompletedProcess([], 0, stdout=old + '\n' + new + '\n', stderr='')
        with patch.object(net_blip.network_drop, 'DEVICE', None), \
                patch.object(net_blip.network_drop.subprocess, 'run', return_value=read) as run:
            found = net_blip.events_since('2026-01-01T00:00:00Z')
        self.assertEqual(['b'], [event['code'] for event in found])
        # the root daemon's own directory, not the empty per-user state/diagnostics (golden G-45 2026-12-17: every count read 0)
        self.assertTrue(run.call_args[0][0][-1].endswith('/user/runtime/daemon/diagnostics'))

    def test_a_windows_client_reads_the_root_daemon_diagnostics(self):
        device = unittest.mock.Mock()
        device.runtime_dir.return_value = PurePath('C:/ProgramData/Paperboat/user/runtime')
        device.matching_lines.return_value = []
        with patch.object(net_blip.network_drop, 'DEVICE', device):
            net_blip.events_since('2026-01-01T00:00:00Z', 'x')
        self.assertEqual(PurePath('C:/ProgramData/Paperboat/root/diagnostics'),
                         device.matching_lines.call_args[0][0])

    def test_a_terminal_that_answers_after_30_seconds_fails_the_row(self):
        clock = Clock()
        with patch.object(net_blip, 'time', clock), patch.object(net_blip, 'Terminal') as terminal, \
                patch.object(net_blip.windows_target, 'is_windows', return_value=True), \
                patch.object(net_blip.winhost, 'terminal_argv', return_value=['pb']), \
                patch.object(net_blip.winhost, 'terminal_env', return_value={}), \
                patch.object(net_blip, 'ready') as ready:
            net_blip.attach('win-1', 'name')
        ready.assert_called_once_with(terminal.return_value, True)  # the shared wait for the shell, cmd.exe's included
        terminal.return_value.close.assert_called_once_with()

    def test_exec_on_a_windows_target_goes_through_cmd(self):
        for windows, argv in ((True, ['cmd', '/c', 'echo', 'blip-ok']), (False, ['echo', 'blip-ok'])):
            with self.subTest(windows=windows), patch.object(net_blip.windows_target, 'is_windows', return_value=windows), \
                    patch.object(net_blip.winhost, 'run_pb', return_value=subprocess.CompletedProcess([], 0, b'blip-ok\r\n', b'')) as run:
                self.assertTrue(net_blip.exec_ok('t'))
            self.assertEqual(['exec', 't', '--', *argv], run.call_args[0][1])


if __name__ == '__main__':
    unittest.main()
