"""G-30's network flow step: a plan without flow logs must answer 409 plan_required; a plan with them must list the exec
to the machine as an allowed flow, and a flow that is not the exec's, not allowed or of another machine does not count."""
import unittest
from types import SimpleNamespace

from e2e.core import verdict as V
from e2e.suites.golden import g30_activity as g30


class T:
    def __init__(self):
        self.notes, self.waited = [], []

    def equal(self, got, want, what):
        if got != want:
            raise V.CheckFailed(f'{what}: got {got!r}, want {want!r}')

    def setup(self, what):
        return _Null()

    def wait_until(self, probe, timeout, what, interval=1.0):
        self.waited.append(timeout)
        value = probe()
        if not value:
            raise V.CheckFailed(f'not within {timeout}s: {what}')
        return value


class _Null:
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


class Account:
    def __init__(self, status, error=None, flows=()):
        self.status, self.error, self.flows, self.calls = status, error, list(flows), []

    def api(self, method, path, body=None, timeout=90):
        self.calls.append(path)
        return self.status, ({'error': {'code': self.error}} if self.error else {'data': {'flows': self.flows}})

    def data(self, method, path, body=None):
        self.calls.append(path)
        return {'flows': self.flows}


def machine(code=0):
    return SimpleNamespace(machine_id='m1', name='box', pb=lambda *a, **k: SimpleNamespace(code=code, stderr=''))


def flow(consumer='exec', outcome='allowed', dest='m1'):
    return {'protocol': consumer, 'outcome': outcome, 'destination': {'machine_id': dest}}


class Flows(unittest.TestCase):
    def setUp(self):
        self._sign_in, g30.common.sign_in = g30.common.sign_in, lambda *a: None

    def tearDown(self):
        g30.common.sign_in = self._sign_in

    def test_free_has_no_flow_logs_and_says_plan_required(self):
        self.assertEqual(g30.flows(T(), Account(409, 'plan_required'), machine()), 'plan_required')

    def test_another_409_is_not_plan_required(self):
        with self.assertRaisesRegex(V.CheckFailed, 'plan without flow logs'):
            g30.flows(T(), Account(409, 'something_else'), machine())

    def test_a_plan_with_flow_logs_lists_the_exec_as_allowed_within_five_minutes(self):
        t = T()
        self.assertEqual(g30.flows(t, Account(200, flows=[flow()]), machine()), 'listed')
        self.assertEqual(t.waited, [g30.FLOW_DELAY])
        self.assertGreaterEqual(g30.FLOW_DELAY, 300)

    def test_a_flow_of_another_consumer_outcome_or_machine_does_not_count(self):
        for wrong in (flow('terminal'), flow(outcome='denied'), flow(dest='m2')):
            with self.assertRaisesRegex(V.CheckFailed, 'allowed flow'):
                g30.flows(T(), Account(200, flows=[wrong]), machine())

    def test_a_failed_exec_fails_before_waiting(self):
        t = T()
        with self.assertRaisesRegex(V.CheckFailed, 'pb exec'):
            g30.flows(t, Account(200), machine(code=255))
        self.assertEqual(t.waited, [])

    def test_the_server_error_other_than_409_fails(self):
        with self.assertRaisesRegex(V.CheckFailed, 'GET /v1/flows'):
            g30.flows(T(), Account(500, 'flows_unavailable'), machine())


if __name__ == '__main__':
    unittest.main()
