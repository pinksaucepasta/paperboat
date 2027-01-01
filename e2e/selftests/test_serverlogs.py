"""A failed cell's evidence: the logs of the server and of the EU and US edge and relay, each cell's own window
whole, redacted and gzipped, and a stream that could not be read says so."""
import gzip
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
from unittest import mock

from e2e.core.redact import Redactor
from e2e.fixtures import serverlogs


def at(epoch, text):
    return f"{time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(epoch))} {text}\n".encode()


class Prepare(unittest.TestCase):
    """The window is [since, until] inclusive at both ends; nothing inside it is dropped or capped."""

    def test_lines_outside_the_window_are_excluded_and_the_boundaries_are_kept(self):
        unknown = b'no stamp yet\n'
        epoch, epoch_tail = at(0, 'the epoch itself'), b'epoch carries on\n'
        before, start = at(999, 'before'), at(1000, 'first inside')
        inside, continuation = at(1005, 'inside'), b'carries on\n'
        slash = b'1970/01/01 00:16:47 slash inside\n'  # 1007
        zone = b'1970-01-01T00:16:50+00:00 last inside\n'  # 1010
        after = at(1011, 'after')
        data = unknown + epoch + epoch_tail + before + start + inside + continuation + slash + zone + after
        kept, have, got = serverlogs.prepare(data, 1000, 1010)
        self.assertEqual(kept, unknown + start + inside + continuation + slash + zone)
        self.assertEqual((have, got), (len(data), len(kept)))

    def test_redaction_is_the_only_change_to_a_kept_line(self):
        redact = Redactor()
        redact.add('hunter2-secret-value')
        data = at(1000, 'the hunter2-secret-value line') + at(2000, 'the hunter2-secret-value outside')
        kept, _, _ = serverlogs.prepare(data, 1000, 1010, redact=redact)
        self.assertEqual(kept, at(1000, 'the [redacted-secret] line'))

    def test_a_stream_with_no_stamps_at_all_is_kept_whole(self):
        kept, _, _ = serverlogs.prepare(b'line one\nline two\n', 1000, 1010)
        self.assertEqual(kept, b'line one\nline two\n')


class ReadLog(unittest.TestCase):
    def test_plain_and_gzipped_logs_read_the_same(self):
        with tempfile.TemporaryDirectory() as directory:
            plain = Path(directory) / 'server.log'
            plain.write_text('a log line\n')
            zipped = Path(directory) / 'server.log.gz'
            zipped.write_bytes(gzip.compress(b'a log line\n'))
            self.assertEqual(serverlogs.read_log(plain), 'a log line\n')
            self.assertEqual(serverlogs.read_log(zipped), 'a log line\n')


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

    def test_lines_outside_the_window_are_excluded(self):
        data = at(900, 'before') + at(1000, 'inside') + at(2000, 'after')
        self.assertEqual(self.read((0, data, b'')), (at(1000, 'inside').decode(), None))

    def test_a_log_it_could_not_read_is_a_problem_not_an_empty_log(self):
        text, problem = self.read((3, b'', b'no route to the node'))
        self.assertEqual(text, '')
        self.assertIn('no route to the node', problem)


class Collect(unittest.TestCase):
    def collect(self, answer=lambda arguments, relay: (0, b'a log line\n', b''), where=('glitchtip.example.test', '42', 'paperboat:v')):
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
                mock.patch.object(serverlogs, 'EDGES', ('eu-1', 'us-west-1', 'edge1')), \
                mock.patch.object(serverlogs.build, 'tracker', lambda: where), \
                mock.patch.dict('os.environ', {}, clear=False):
            serverlogs.collect(self.t, self.directory, 1000.0, 1060.0)
        return (self.directory / 'window.txt').read_text()

    def test_it_reads_the_tracker_the_build_reports_to(self):
        where = ('glitchtip.example.test', '42', 'paperboat:2026.12.03.2')
        self.collect(where=where)
        self.assertIn((('tracker-events', *where), False), self.asked)
        self.assertTrue((self.directory / 'tracker-events.json').is_file())

    def test_a_build_without_a_tracker_says_so(self):
        window = self.collect(where=None)
        self.assertIn('NOT COLLECTED tracker-events.json', window)

    def test_it_reads_the_server_and_every_regions_edge_and_relay_gzipped(self):
        window = self.collect()
        self.assertEqual(self.asked, [(('server-logs',), False),
                                      (('edge-logs', 'eu-1'), False), (('edge-logs', 'eu-1'), True),
                                      (('edge-logs', 'us-west-1'), False), (('edge-logs', 'us-west-1'), True),
                                      (('edge-logs', 'edge1'), False), (('edge-logs', 'edge1'), True),
                                      (('tracker-events', 'glitchtip.example.test', '42', 'paperboat:v'), False)])
        self.assertEqual(sorted(path.name for path in self.directory.glob('*.log.gz')),
                         ['edge-edge1.log.gz', 'edge-eu-1.log.gz', 'edge-us-west-1.log.gz', 'relay-edge1.log.gz',
                          'relay-eu-1.log.gz', 'relay-us-west-1.log.gz', 'server.log.gz'])
        self.assertEqual(list(self.directory.glob('*.log')), [])
        for path in self.directory.glob('*.log.gz'):
            self.assertEqual(serverlogs.read_log(path), 'a log line\n')
        self.assertNotIn('NOT COLLECTED', window)
        self.assertIn('WINDOWED server.log.gz:', window)
        self.t.note.assert_not_called()

    def test_a_quiet_node_is_not_a_missing_one(self):
        self.assertNotIn('NOT COLLECTED', self.collect(lambda *a: (0, b'', b'')))
        self.assertEqual(serverlogs.read_log(self.directory / 'server.log.gz'), '')
        self.t.note.assert_not_called()

    def test_every_way_of_not_reading_a_stream_is_said_and_the_others_are_still_read(self):
        for failure, said in (((0, b'', b'host must be eu-1 or us-west-1\n'), 'host must be'),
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
                    self.assertNotIn(f'{name}.gz:', note)
                    self.assertNotIn(f'NOT COLLECTED {name}', window)
                self.assertIn(said, note)
                self.assertNotIn('hunter2', note + window)
                self.assertTrue((self.directory / 'edge-us-west-1.log.gz').read_bytes())
                self.assertTrue(serverlogs.read_log(self.directory / 'edge-us-west-1.log.gz'))

    def test_log_lines_that_mention_ssh_among_others_are_logs(self):
        self.collect(lambda *a: (0, b'ssh: handshake failed for a client\nedge ready\n', b''))
        self.t.note.assert_not_called()

    def test_the_window_gzipped_and_redacted_is_what_is_stored(self):
        # the collect window is [1000-15, 1060+15], both ends inclusive
        data = (at(984, 'just before') + at(985, 'first inside hunter2-secret-value')
                + at(1075, 'last inside') + at(1076, 'just after'))
        window = self.collect(lambda arguments, relay: (0, data if arguments[0] == 'server-logs' else b'x\n', b''))
        kept = gzip.decompress((self.directory / 'server.log.gz').read_bytes())
        self.assertEqual(kept, at(985, 'first inside [redacted-secret]') + at(1075, 'last inside'))
        self.assertTrue((self.directory / 'server.log.gz').read_bytes().startswith(b'\x1f\x8b'))
        self.assertFalse((self.directory / 'server.log').exists())
        self.assertIn('WINDOWED server.log.gz:', window)
        self.assertNotIn('CUT SHORT', window)

    def test_a_large_log_keeps_every_line_in_the_window_and_nothing_outside(self):
        stamps = [time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(985 + offset)).encode() for offset in range(91)]
        padding = b'x' * 70
        inside = []
        for number in range(500_000):
            secret = b' hunter2-secret-value' if number == 0 else b''
            inside.append(stamps[number % 91] + b' payload-' + str(number).encode() + b' ' + padding + secret + b'\n')
        expected = b''.join(inside)
        data = at(900, 'before the window') + expected + at(2000, 'after the window')
        del inside
        self.assertGreater(len(data), 40_000_000)
        self.collect(lambda arguments, relay: (0, data if arguments[0] == 'server-logs' else b'x\n', b''))
        stored = (self.directory / 'server.log.gz').read_bytes()
        self.assertEqual(gzip.decompress(stored), expected.replace(b'hunter2-secret-value', b'[redacted-secret]'))
        self.assertEqual(serverlogs.read_log(self.directory / 'server.log.gz'),
                         expected.decode().replace('hunter2-secret-value', '[redacted-secret]'))
        self.assertLess(len(stored), len(expected))


if __name__ == '__main__':
    unittest.main()
