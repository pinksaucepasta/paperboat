"""G-59 (TLS-inspecting proxy rig): metadata, proxy.log CONNECT parsing, tunnel-domain matching, and client-configuration lookup."""
import io
import json
import types
import unittest
import urllib.error
from unittest import mock

from e2e.core import config, meta, platforms as P, plan, verdict as V
from e2e.suites.golden import g59_tls_inspect as g59


class MetaAndPlan(unittest.TestCase):
    def test_row_is_registered_and_classified(self):
        test = meta.load('G-59')
        self.assertEqual(test.id, 'G-59')
        self.assertEqual(tuple(test.platforms), P.HOSTS)
        self.assertEqual(test.needs, ('account', 'devices:2'))
        self.assertEqual(plan.kind('G-59'), plan.OWN)
        self.assertEqual(plan.placement(['G-59'], P.LINUX), 'systemd', 'its firewall rules run in a privileged box (measured 2026-12-17)')
        self.assertEqual(plan.ROWS['G-59'].box, '')


class ProxyLogChecks(unittest.TestCase):
    BASE = 'runtime.example.test'

    def test_valid_tunnel_connect_passes_and_direct_ports_are_absent(self):
        log = '\n'.join([
            '2026-12-09T10:00:00Z\tCONNECT\tapi.example.test:443',
            '2026-12-09T10:00:05Z\tCONNECT\teu-alpha.runtime.example.test:443',
            '2026-12-09T10:00:06Z\tTLS-FAIL-SERVER\t1.2.3.4:443\tself-signed',
        ])
        connects = g59.connect_hosts(log)
        self.assertEqual(connects, [('api.example.test', '443'), ('eu-alpha.runtime.example.test', '443')])
        self.assertEqual(g59.tunnel_connect_problems(connects, self.BASE), [])

    def test_direct_carrier_or_relay_port_fails(self):
        for port in ('7272', '7274'):
            log = '\n'.join([
                '2026-12-09T10:00:00Z\tCONNECT\teu-alpha.runtime.example.test:443',
                f'2026-12-09T10:00:01Z\tCONNECT\tedge.example.test:{port}',
            ])
            problems = g59.tunnel_connect_problems(g59.connect_hosts(log), self.BASE)
            self.assertTrue(any(':7272/:7274' in p for p in problems), problems)

    def test_machine_prefix_or_missing_tunnel_connect_fails(self):
        log = '\n'.join([
            '2026-12-09T10:00:00Z\tCONNECT\tapi.example.test:443',
            '2026-12-09T10:00:01Z\tCONNECT\tmachine-abc.runtime.example.test:443',
            '2026-12-09T10:00:02Z\tCONNECT\tsinglelabel.runtime.example.test:443',
        ])
        problems = g59.tunnel_connect_problems(g59.connect_hosts(log), self.BASE)
        self.assertEqual(len(problems), 1)
        self.assertIn('<region>-<label>.runtime.example.test:443', problems[0])

    def test_empty_log_fails(self):
        problems = g59.tunnel_connect_problems(g59.connect_hosts(''), self.BASE)
        self.assertEqual(problems, ['mitmproxy proxy.log recorded no CONNECT requests'])


class RuntimeDomain(unittest.TestCase):
    def test_reads_runtime_base_domain_from_client_configuration(self):
        class Opened:
            def __init__(self, body):
                self._body = json.dumps(body).encode()
            def __enter__(self):
                return types.SimpleNamespace(read=lambda: self._body)
            def __exit__(self, *exc):
                return False

        with mock.patch.object(config, 'api_url', return_value='https://api.example.test'):
            got = g59.runtime_base_domain(opener=lambda req, timeout=None: Opened({'data': {'runtime_base_domain': 'Runtime.Example.Test.'}}))
        self.assertEqual(got, 'runtime.example.test')

        with mock.patch.object(config, 'api_url', return_value='https://api.example.test'):
            with self.assertRaises(V.SetupError):
                g59.runtime_base_domain(opener=lambda req, timeout=None: Opened({'data': {}}))
            with self.assertRaises(V.SetupError):
                def fail(req, timeout=None):
                    raise urllib.error.URLError('down')
                g59.runtime_base_domain(opener=fail)


class StageAndTeardown(unittest.TestCase):
    def test_stage_rig_copies_all_three_rig_files_and_fails_clearly_if_missing(self):
        import tempfile
        from pathlib import Path
        written = {}
        fake = types.SimpleNamespace(
            is_windows=False, workdir='/tmp/w',
            path=lambda *parts: '/'.join(parts),
            sh=lambda cmd, timeout=60: types.SimpleNamespace(ok=lambda: None),
            write=lambda path, data: written.__setitem__(path, data),
        )
        with tempfile.TemporaryDirectory() as d:
            rig = Path(d)
            for name in g59.RIG_FILES:
                (rig / name).write_text(f'# {name}\n')
            with mock.patch.object(g59, 'RIG_DIR', rig):
                staged = g59.stage_rig(fake)
            self.assertEqual(staged, '/tmp/w/tls-inspect')
            self.assertEqual(set(written), {f'/tmp/w/tls-inspect/{n}' for n in g59.RIG_FILES})

            (rig / 'rig.sh').unlink()
            with mock.patch.object(g59, 'RIG_DIR', rig):
                with self.assertRaisesRegex(V.SetupError, 'tools/tls-inspect/'):
                    g59.stage_rig(fake)


if __name__ == '__main__':
    unittest.main()
