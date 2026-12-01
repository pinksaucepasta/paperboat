"""A failed cell's evidence: the logs of the server and of the EU and US edge and relay, and a stream that could not be
read says so."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core.redact import Redactor
from e2e.fixtures import serverlogs, uninstall
from e2e.platforms.linux import LinuxDevice


class Collect(unittest.TestCase):
    def collect(self, answer=lambda arguments, relay: (0, b'a log line\n', b'')):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory, self.asked = Path(directory.name), []
        self.t = mock.Mock(support_refs=[], redact=Redactor())
        self.t.redact.add('hunter2-secret-value')

        def run(argv, env=None, **_):
            relay = env.get('RELAY') == '1'
            self.asked.append((tuple(argv[1:-2]), relay))
            found = answer(argv[1:], relay)
            if isinstance(found, BaseException):
                raise found
            return subprocess.CompletedProcess(argv, *found)
        with mock.patch.object(serverlogs, 'TOOL', Path(__file__)), mock.patch.object(serverlogs.subprocess, 'run', run), \
                mock.patch.dict('os.environ', {}, clear=False):
            serverlogs.collect(self.t, self.directory, 1000.0, 1060.0)
        return (self.directory / 'window.txt').read_text()

    def test_it_reads_the_server_and_both_regions_edge_and_relay(self):
        window = self.collect()
        self.assertEqual(self.asked, [(('server-logs',), False),
                                      (('edge-logs', 'eu-1'), False), (('edge-logs', 'eu-1'), True),
                                      (('edge-logs', 'us-west-1'), False), (('edge-logs', 'us-west-1'), True)])
        self.assertEqual(sorted(path.name for path in self.directory.glob('*.log')),
                         ['edge-eu-1.log', 'edge-us-west-1.log', 'relay-eu-1.log', 'relay-us-west-1.log', 'server.log'])
        self.assertNotIn('NOT COLLECTED', window)
        self.t.note.assert_not_called()

    def test_a_quiet_node_is_not_a_missing_one(self):
        self.assertNotIn('NOT COLLECTED', self.collect(lambda *a: (0, b'', b'')))
        self.t.note.assert_not_called()

    def test_every_way_of_not_reading_a_stream_is_said_and_the_others_are_still_read(self):
        for failure, said in (((0, b'', b'host must be eu-1 or oracle\n'), 'host must be'),
                              ((255, b'', b'connection lost\n'), 'exit 255'),
                              ((0, b'ssh: connect to host x port 22: Connection timed out\n', b''), 'timed out'),
                              (subprocess.TimeoutExpired('tool', 120), 'TimeoutExpired'),
                              ((0, b'', b'refused hunter2-secret-value\n'), 'refused')):
            with self.subTest(said=said):
                window = self.collect(lambda arguments, relay:
                                      failure if 'us-west-1' in arguments else (0, b'a log line\n', b''))
                self.assertEqual(len(self.asked), 5)
                (key, note), = [call.args for call in self.t.note.call_args_list]
                self.assertEqual(key, 'logs_not_collected')
                for name in ('edge-us-west-1.log', 'relay-us-west-1.log'):
                    self.assertIn(name, note)
                    self.assertIn(f'NOT COLLECTED {name}', window)
                for name in ('server.log', 'edge-eu-1.log', 'relay-eu-1.log'):  # those were read
                    self.assertNotIn(f'{name}:', note)
                    self.assertNotIn(f'NOT COLLECTED {name}', window)
                self.assertIn(said, note)
                self.assertNotIn('hunter2', note + window)
                self.assertTrue((self.directory / 'edge-us-west-1.log').read_bytes())

    def test_a_stream_longer_than_the_limit_keeps_the_newest_and_says_what_is_missing(self):
        lines = b''.join(b'2026-12-01T12:%02d:00Z line\n' % minute for minute in range(40))
        with mock.patch.object(serverlogs, 'LIMIT', 200):
            window = self.collect(lambda arguments, relay: (0, lines if arguments[0] == 'server-logs' else b'x\n', b''))
        kept = (self.directory / 'server.log').read_bytes()
        self.assertEqual(kept, lines[-200:])
        self.assertIn(f'CUT SHORT server.log: only the newest 200 of {len(lines)} bytes kept, from 2026-12-01T12:3',
                      window)
        self.assertNotIn('CUT SHORT edge', window)
        (key, note), = [call.args for call in self.t.note.call_args_list]
        self.assertEqual((key, note.split(':')[0]), ('logs_cut_short', 'server.log'))

    def test_log_lines_that_mention_ssh_among_others_are_logs(self):
        self.collect(lambda *a: (0, b'ssh: handshake failed for a client\nedge ready\n', b''))
        self.t.note.assert_not_called()


class BeforeUninstall(unittest.TestCase):
    def test_of_the_renewal_records_only_the_backoffs_two_fields_are_read(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        home, tools = Path(directory.name) / 'home', Path(directory.name) / 'tools'
        runtime = home / '.local/state/paperboat/runtime'
        runtime.mkdir(parents=True)
        tools.mkdir()
        (runtime / 'renewal-backoff.json').write_text(json.dumps(
            {'failures': 3, 'retry_at': '2026-12-01T12:30:00Z', 'token': 'must-not-appear'}))
        (runtime / 'renewal-refused.json').write_text('{"credential": "must-not-appear-either"}')
        (runtime / 'hostd-startup-error.log').write_text('hostd could not start: reason\n')
        (runtime / 'runtime-identity.json').write_text('{"secret": "never-read"}')
        (tools / 'sudo').write_text('#!/bin/sh\nshift\nexec "$@"\n')
        (tools / 'sudo').chmod(0o755)
        done = subprocess.run(['sh', '-c', LinuxDevice.RUNTIME_STATE], capture_output=True, text=True, timeout=30,
                              env=dict(os.environ, HOME=str(home), PATH=f'{tools}:{os.environ["PATH"]}'))
        self.assertEqual(done.returncode, 0, done.stderr)
        for wanted in ('renewal-backoff.json modified ', 'failures 3 retry_at 2026-12-01T12:30:00Z',
                       'renewal-refused.json present', 'hostd could not start: reason'):
            self.assertIn(wanted, done.stdout)
        for secret in ('must-not-appear', 'never-read'):
            self.assertNotIn(secret, done.stdout)

    def test_the_services_own_logs_are_read_without_a_keyword_filter(self):
        script = LinuxDevice.unit_journals('--since=@100')
        self.assertIn('sudo -n journalctl --since=@100 -u "paperboat*"', script)
        self.assertIn('journalctl --user --since=@100 -u "paperboat*"', script)
        self.assertNotIn('grep', script)

    def test_it_is_saved_redacted_before_uninstall_and_never_fails_the_cell(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        t = mock.Mock(dir=Path(directory.name))
        device = mock.Mock(label='eu')
        device.before_uninstall.return_value = 'x/renewal-backoff.json modified now\n  failures 2\n'
        uninstall.save_runtime_state(t, device)
        saved = Path(directory.name) / 'before-uninstall'
        device.before_uninstall.assert_called_once_with(saved)
        t.scrub.assert_called_once_with(saved)
        self.assertEqual(t.note.call_args.args[0], 'renewal_state_before_uninstall_eu')
        device.before_uninstall.side_effect = RuntimeError('the machine is slow')
        uninstall.save_runtime_state(t, device)
        self.assertIn('not saved', t.log.call_args.args[0])

    def test_the_check_saves_it_before_it_uninstalls(self):
        order = []
        device = mock.MagicMock(label='eu', pb_installs={None: '/usr/bin/pb'})
        device.uninstall_installs.side_effect = lambda: order.append('uninstall') or []
        with mock.patch.object(uninstall, 'not_wanted', return_value=None), \
                mock.patch.object(uninstall, 'gone', return_value=None), \
                mock.patch.object(uninstall.guard, 'require_wipeable'), \
                mock.patch.object(uninstall, 'read_inbox', return_value=(None, None)), \
                mock.patch.object(uninstall, 'save_runtime_state', lambda t, d: order.append('save')):
            try:
                uninstall.check(mock.MagicMock(), device, mock.MagicMock())
            except Exception:
                pass
        self.assertEqual(order[:2], ['save', 'uninstall'])


if __name__ == '__main__':
    unittest.main()
