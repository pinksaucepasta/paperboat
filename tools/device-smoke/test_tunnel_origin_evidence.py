"""What a failed tunnel_origin_rows cell records about the visitor's unexpected answer (no network, no device)."""
import contextlib
import datetime
import io
import json
import os
import sys
import unittest
from unittest import mock

# tunnel_origin_rows imports grpc and cryptography and bootstraps a venv on import; stub those out for these unit tests.
STUBBED = ['grpc', 'cryptography', 'cryptography.x509', 'cryptography.x509.oid', 'cryptography.hazmat',
           'cryptography.hazmat.primitives', 'cryptography.hazmat.primitives.asymmetric', 'grpc_health', 'grpc_health.v1']
with mock.patch.dict(os.environ, {'TOR_VENV': '1'}), mock.patch.dict(sys.modules, {name: mock.MagicMock() for name in STUBBED}):
    import tunnel_origin_rows as rows


class FakeResponse:
    def __init__(self, status, headers=None, body=b'', edge_ip='203.0.113.7'):
        self.status = status
        self._headers = {name.lower(): value for name, value in (headers or {}).items()}
        self._body = body
        self.edge_ip = edge_ip

    def getheader(self, name, default=None):
        return self._headers.get(name.lower(), default)

    def read(self, amount=-1):
        return self._body


class FakeSocket:
    def __init__(self, peer):
        self.peer = peer

    def getpeername(self):
        return (self.peer, 443)


class FakeConnection:
    """Stands in for http.client.HTTPSConnection in visit(): one canned answer, the edge it 'reached' is its socket's peer."""
    answer = None
    peer = '203.0.113.7'

    def __init__(self, host, port, timeout=None, context=None):
        self.sock = None

    def request(self, method, path, body=None, headers=None):
        self.sock = FakeSocket(self.peer)

    def getresponse(self):
        return self.answer

    def close(self):
        self.sock = None


class DescribeFailureTests(unittest.TestCase):
    def test_records_the_paperboat_headers_reference_edge_and_a_300_byte_head(self):
        body = b'x' * 1000
        response = FakeResponse(502, {'X-Paperboat-Error': 'origin_refused', 'X-Paperboat-Origin-Failure': 'connect: refused',
                                      'X-Paperboat-Reference': 'support_0f0e1d2c-3b4a-4958-8a7b-6c5d4e3f2a1b'}, body, edge_ip='198.51.100.4')
        evidence = rows.describe_failure(502, response, body)
        self.assertEqual(502, evidence['status'])
        self.assertEqual('origin_refused', evidence['x_paperboat_error'])
        self.assertEqual('connect: refused', evidence['x_paperboat_origin_failure'])
        self.assertEqual('support_0f0e1d2c-3b4a-4958-8a7b-6c5d4e3f2a1b', evidence['reference'])
        self.assertEqual('198.51.100.4', evidence['edge'])
        self.assertEqual(300, len(evidence['body_head']))
        parsed = datetime.datetime.fromisoformat(evidence['time_utc'])
        self.assertEqual(datetime.timedelta(0), parsed.utcoffset())

    def test_takes_the_reference_from_the_error_page_when_no_header_carries_it(self):
        page = b'<p class="meta">Error 502 \xc2\xb7 Reference <code class="ref">support_abcdef12-3456-4789-8abc-def012345678</code></p>'
        evidence = rows.describe_failure(502, FakeResponse(502, {'X-Paperboat-Error': 'origin_tls'}, page), page)
        self.assertEqual('support_abcdef12-3456-4789-8abc-def012345678', evidence['reference'])
        self.assertEqual('', rows.describe_failure(502, FakeResponse(502), b'no reference here')['reference'])

    def test_never_records_cookie_authorization_or_set_cookie(self):
        body = b'Cookie: session=SECRET-ONE\r\nAuthorization: Bearer SECRET-TWO\r\nset-cookie: token=SECRET-THREE; Path=/\r\nkeep this line'
        response = FakeResponse(500, {'Set-Cookie': 'session=SECRET-FOUR', 'Authorization': 'Bearer SECRET-FIVE', 'Cookie': 'a=SECRET-SIX'}, body)
        text = json.dumps(rows.describe_failure(500, response, body))
        for secret in ('SECRET-ONE', 'SECRET-TWO', 'SECRET-THREE', 'SECRET-FOUR', 'SECRET-FIVE', 'SECRET-SIX'):
            self.assertNotIn(secret, text)
        self.assertIn('keep this line', text)
        self.assertIn('[redacted]', text)

    def test_a_connection_that_failed_has_no_response_and_no_edge(self):
        evidence = rows.describe_failure(0, None, b'')
        self.assertEqual(0, evidence['status'])
        self.assertEqual('', evidence['edge'])
        self.assertEqual('', evidence['x_paperboat_error'])
        self.assertEqual('', evidence['body_head'])


class CellEvidenceTests(unittest.TestCase):
    def setUp(self):
        self.saved = list(rows.CELLS)
        rows.CELLS.clear()
        rows._LAST.answer = None

    def tearDown(self):
        rows.CELLS[:] = self.saved
        rows._LAST.answer = None

    def record(self, *args, **kwargs):
        with contextlib.redirect_stdout(io.StringIO()):
            rows.cell('unit', 'a cell', *args, **kwargs)
        return rows.CELLS[-1]

    def test_a_failed_cell_records_the_last_visitor_answer_it_judged(self):
        rows._LAST.answer = (502, FakeResponse(502, {'X-Paperboat-Error': 'origin_tls'}, b'tls broke'), b'tls broke')
        record = self.record(False, 'expected a 200')
        self.assertEqual('FAILED', record['result'])
        self.assertEqual('origin_tls', record['evidence']['x_paperboat_error'])
        self.assertIsNone(getattr(rows._LAST, 'answer'))  # consumed: the next cell does not see it

    def test_expected_non_2xx_in_a_passing_cell_is_not_recorded(self):
        rows._LAST.answer = (502, FakeResponse(502, {'X-Paperboat-Error': 'origin_tls'}), b'')
        record = self.record(True, 'expects the 502 origin_tls page')
        self.assertEqual('ok', record['result'])
        self.assertNotIn('evidence', record)

    def test_a_2xx_answer_is_not_recorded_even_when_the_cell_fails(self):
        rows._LAST.answer = (200, FakeResponse(200), b'fine')
        self.assertNotIn('evidence', self.record(False, 'a 200 with the wrong header'))

    def test_polled_evidence_is_used_and_no_evidence_is_added_when_it_is_empty(self):
        polled = rows.describe_failure(502, FakeResponse(502, {'X-Paperboat-Error': 'origin_refused'}), b'')
        self.assertEqual(polled, self.record(False, 'keep-alive', evidence=polled)['evidence'])
        self.assertNotIn('evidence', self.record(False, 'edges', evidence={}))


class VisitRecordsTheEdgeTests(unittest.TestCase):
    def test_visit_keeps_the_edge_that_answered_and_a_failed_cell_reports_it(self):
        FakeConnection.answer = FakeResponse(502, {'X-Paperboat-Error': 'origin_redirect_loop', 'X-Paperboat-Reference': 'support_11111111-2222-4333-8444-555555555555'},
                                             b'<p>HTTP-to-HTTPS redirect</p>', edge_ip='')
        with mock.patch.object(rows.http.client, 'HTTPSConnection', FakeConnection):
            status, response, body = rows.visit('tunnel.example.test', '/force')
        self.assertEqual(502, status)
        self.assertEqual('203.0.113.7', response.edge_ip)
        with contextlib.redirect_stdout(io.StringIO()):
            rows.cell('unit', 'loop page', False, 'expected the loop page')
        record = rows.CELLS.pop()
        self.assertEqual('origin_redirect_loop', record['evidence']['x_paperboat_error'])
        self.assertEqual('203.0.113.7', record['evidence']['edge'])
        self.assertEqual('support_11111111-2222-4333-8444-555555555555', record['evidence']['reference'])

    def test_fetch_via_names_the_chosen_edge_and_status_via_is_still_the_status(self):
        class PinnedStub:
            def __init__(self, host, ip, **kwargs):
                self.ip = ip

            def request(self, method, path):
                pass

            def getresponse(self):
                return FakeResponse(503, {'X-Paperboat-Error': 'origin_timeout'}, b'slow')

            def close(self):
                pass

        with mock.patch.object(rows, 'PinnedConnection', PinnedStub):
            status, response, body = rows.fetch_via('tunnel.example.test', '192.0.2.10')
            self.assertEqual(503, status)
            self.assertEqual('192.0.2.10', response.edge_ip)
            self.assertEqual(b'slow', body)
            self.assertEqual(503, rows.status_via('tunnel.example.test', '192.0.2.10'))


if __name__ == '__main__':
    unittest.main()
