"""A failed cell's evidence: the logs of the server and of the EU and US edge and relay, and a stream that could not be
read says so."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core.redact import Redactor
from e2e.fixtures import serverlogs


class ServerText(unittest.TestCase):
    def read(self, answer):
        def run(argv, **_):
            self.asked = argv[1:]
            return subprocess.CompletedProcess(argv, *answer)
        with mock.patch.object(serverlogs, 'TOOL', Path(__file__)), mock.patch.object(serverlogs.subprocess, 'run', run):
            return serverlogs.server_text(1000.0, 1060.0)

    def test_it_returns_the_window_of_the_server_log(self):
        self.assertEqual(self.read((0, b'line one\nline two\n', b'')), ('line one\nline two\n', None))
        self.assertEqual(self.asked[0], 'server-logs')
        self.assertEqual(len(self.asked), 3)

    def test_a_log_it_could_not_read_is_a_problem_not_an_empty_log(self):
        text, problem = self.read((3, b'', b'no route to the node'))
        self.assertEqual(text, '')
        self.assertIn('no route to the node', problem)


class Collect(unittest.TestCase):
    def collect(self, answer=lambda arguments, relay: (0, b'a log line\n', b''), where=('o1.ingest.de.sentry.io', '42', 'paperboat:v')):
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
                mock.patch.object(serverlogs.build, 'tracker', lambda: where), \
                mock.patch.dict('os.environ', {}, clear=False):
            serverlogs.collect(self.t, self.directory, 1000.0, 1060.0)
        return (self.directory / 'window.txt').read_text()

    def test_it_reads_the_tracker_the_build_reports_to(self):
        where = ('o1.ingest.de.sentry.io', '42', 'paperboat:2026.12.03.2')
        self.collect(where=where)
        self.assertIn((('tracker-events', *where), False), self.asked)
        self.assertTrue((self.directory / 'tracker-events.json').is_file())

    def test_a_build_without_a_tracker_says_so(self):
        window = self.collect(where=None)
        self.assertIn('NOT COLLECTED tracker-events.json', window)

    def test_it_reads_the_server_and_every_regions_edge_and_relay(self):
        window = self.collect()
        self.assertEqual(self.asked, [(('server-logs',), False),
                                      (('edge-logs', 'eu-1'), False), (('edge-logs', 'eu-1'), True),
                                      (('edge-logs', 'us-west-1'), False), (('edge-logs', 'us-west-1'), True),
                                      (('edge-logs', 'anvit'), False), (('edge-logs', 'anvit'), True),
                                      (('tracker-events', 'o1.ingest.de.sentry.io', '42', 'paperboat:v'), False)])
        self.assertEqual(sorted(path.name for path in self.directory.glob('*.log')),
                         ['edge-anvit.log', 'edge-eu-1.log', 'edge-us-west-1.log', 'relay-anvit.log', 'relay-eu-1.log',
                          'relay-us-west-1.log', 'server.log'])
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
                self.assertEqual(len(self.asked), 8)  # server, 3 edges, 3 relays, the tracker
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


if __name__ == '__main__':
    unittest.main()
