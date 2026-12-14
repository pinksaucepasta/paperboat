"""G-63 and its hold fixture: the judge's 115-130 s window, the edge idle guard, the holder against real
sockets (EOF vs reset, busy echo, the sabotage feed) and the row's registration."""
import json
import socket
import struct
import threading
import unittest

from e2e.core import meta, plan
from e2e.fixtures import idle_streams, release_edges as E
from e2e.suites.golden import g63_edge_idle as row


def good(spec):
    result = {'name': spec['name'], 'busy': spec['busy'], 'opened': True, 'opened_utc': '2026-01-01T00:00:00.000+00:00'}
    if spec['busy']:
        return dict(result, closed=None, age=205.1, sent=21, echoed=21, alive_utc='2026-01-01T00:03:25.100+00:00')
    return dict(result, closed='eof', after=120.0, age=120.0, sent=0, echoed=0, closed_utc='2026-01-01T00:02:00.000+00:00')


class Judging(unittest.TestCase):
    def quiet(self, **kw):
        return row.judge(dict(good({'name': 'q', 'busy': False}), **kw))[0]

    def busy(self, **kw):
        return row.judge(dict(good({'name': 'b', 'busy': True}), **kw))[0]

    def test_a_quiet_stream_passes_only_with_a_clean_eof_inside_the_window(self):
        self.assertTrue(self.quiet(after=115.0))
        self.assertTrue(self.quiet(after=130.0))
        for kw in ({'after': 90.1}, {'after': 114.9}, {'after': 130.1}, {'closed': 'rst'}, {'closed': 'error: x'}):
            self.assertFalse(self.quiet(**kw), kw)
        self.assertFalse(self.quiet(closed=None, alive_utc='2026-01-01T00:03:25.000+00:00'))
        self.assertFalse(row.judge({'name': 'q', 'busy': False, 'opened': False, 'error': 'no'})[0])

    def test_a_busy_stream_passes_only_alive_at_200_s_with_every_byte_back(self):
        self.assertTrue(self.busy())
        for kw in ({'age': 199.9}, {'echoed': 20}, {'sent': 19, 'echoed': 19}):
            self.assertFalse(self.busy(**kw), kw)
        self.assertFalse(self.busy(closed='eof', after=3.0, closed_utc='2026-01-01T00:02:00.000+00:00'))


class Guard(unittest.TestCase):
    def edge(self, region, idle):
        return E.Edge(region, 'root@x', 'cid', 'node_x', 'https://api.example.test', idle)

    def test_only_an_edge_at_the_rows_limit_is_usable(self):
        self.assertEqual([], row.idle_problems([self.edge('eu', 120.0)]))
        problems = row.idle_problems([self.edge('eu', 120.0), self.edge('us', 3600.0)])
        self.assertEqual(1, len(problems))
        self.assertIn('us', problems[0])
        self.assertIn('3600', problems[0])


class ParsedStreams(unittest.TestCase):
    def test_the_last_json_line_is_the_result(self):
        text = 'noise\n' + json.dumps({'streams': [{'name': 'a'}]}) + '\n'
        self.assertEqual([{'name': 'a'}], row.parsed_streams(text))

    def test_no_result_line_is_an_error(self):
        for text in ('', 'nothing json\n', '{"streams": 3}'):
            with self.assertRaises(RuntimeError):
                row.parsed_streams(text)


class Holder(unittest.TestCase):
    """The holder against real sockets on this computer (sub-second holds)."""

    def serve(self, handle):
        listener = socket.socket()
        listener.bind(('127.0.0.1', 0))
        listener.listen()
        self.addCleanup(listener.close)

        def accept():
            connection, _ = listener.accept()
            try:
                handle(connection)
            finally:
                connection.close()
        threading.Thread(target=accept, daemon=True).start()
        return {'name': 's', 'host': '127.0.0.1', 'port': listener.getsockname()[1], 'busy': False}

    def held(self, handle, hold=0.8, **spec):
        return idle_streams.hold_one(dict(self.serve(handle), **spec), hold, 0.3, 5)

    def echo(self, connection):
        while True:
            data = connection.recv(100)
            if not data:
                return
            connection.sendall(data)

    def test_a_fin_is_eof(self):
        def ending(connection):
            connection.sendall(connection.recv(100))
            connection.shutdown(socket.SHUT_RDWR)
        result = self.held(ending, hold=2)
        self.assertEqual('eof', result['closed'], result)

    def test_a_reset_is_not_an_eof(self):
        def ending(connection):
            connection.sendall(connection.recv(100))
            connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack('ii', 1, 0))
            connection.close()
        self.assertEqual('rst', self.held(ending, hold=2)['closed'])

    def test_a_busy_stream_gets_every_byte_back(self):
        result = self.held(self.echo, hold=1.2, busy=True)
        self.assertIsNone(result['closed'], result)
        self.assertEqual(result['sent'], result['echoed'])
        self.assertGreaterEqual(result['sent'], 3)

    def test_a_fed_quiet_stream_stays_alive(self):
        """The sabotage mechanics: feed bytes keep a quiet stream from ever idling out."""
        result = self.held(self.echo, hold=1.1, feed=0.3)
        self.assertIsNone(result['closed'], result)
        self.assertGreaterEqual(result['sent'], 3)
        self.assertEqual(result['sent'], result['echoed'])


class Registration(unittest.TestCase):
    def test_the_row_is_linux_only_own_with_two_machines(self):
        test = meta.collect()['G-63']
        self.assertEqual(('linux',), test.platforms)
        self.assertIn('quiet-fed', test.breaks)
        self.assertIn('devices:2', test.needs)
        self.assertEqual(plan.OWN, plan.kind('G-63'))


if __name__ == '__main__':
    unittest.main()
