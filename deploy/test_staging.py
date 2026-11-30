"""staging.py: the build's source archive is the repository root of the commit (it was the deploy directory: no server/ to build)."""
import importlib.util
import io
import contextlib
import hashlib
import json
import os
import re
import shlex
import sys
import tempfile
import subprocess
import tarfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location('staging', Path(__file__).with_name('staging.py'))
staging = importlib.util.module_from_spec(spec)
spec.loader.exec_module(staging)


class SourceArchiveTest(unittest.TestCase):
    def test_archive_holds_every_module_the_image_builds_from_and_not_the_excluded_trees(self):
        head = subprocess.run(['git', 'rev-parse', 'HEAD'], capture_output=True, text=True, check=True, cwd=staging.REPO).stdout.strip()
        short, full, tar = staging.source_archive('HEAD')
        self.assertEqual(full, head)
        self.assertTrue(full.startswith(short))
        names = tarfile.open(fileobj=io.BytesIO(tar)).getnames()
        for required in ('server/deploy/Dockerfile', 'go.work', 'shared', 'cli', 'deploy/staging.py'):
            self.assertIn(required, names)
        self.assertFalse([n for n in names if n.split('/')[0] in ('console', 'marketing', 'tools')])


class BuildVersionTest(unittest.TestCase):
    def test_build_version_matches_the_dockerfile_pattern(self):
        import re
        calls = []
        original = (staging.subprocess.run, staging.ssh, staging.source_archive)
        staging.source_archive = lambda commit: ('abcdef0', 'abcdef0123456789abcdef0123456789abcdef01', b'')
        staging.subprocess.run = lambda *a, **k: type('Done', (), {'returncode': 0, 'stderr': b''})()
        staging.ssh = lambda host, script, **k: calls.append(script)
        try:
            staging.build('HEAD')
        finally:
            staging.subprocess.run, staging.ssh, staging.source_archive = original
        version = re.search(r'PAPERBOAT_VERSION=(\S+)', calls[0]).group(1)
        self.assertRegex(version, r'^[0-9]{4}\.[0-9]{2}\.[0-9]{2}\.(0|[1-9][0-9]*)$')  # server/deploy/Dockerfile's check


class MainOnlyTest(unittest.TestCase):
    """Staging migrates only what main holds."""

    def run_with(self, ancestor_code):
        calls = []
        original = staging.subprocess.run

        def fake(command, **kwargs):
            calls.append(command)
            return type('Done', (), {'returncode': ancestor_code if 'merge-base' in command else 0, 'stderr': b'', 'stdout': b''})()
        staging.subprocess.run = fake
        try:
            staging.require_main('abcdef0123456789abcdef0123456789abcdef01', 'the commit')
        finally:
            staging.subprocess.run = original
        return calls

    def test_a_commit_on_main_passes_and_one_off_main_is_refused(self):
        calls = self.run_with(0)
        self.assertIn(['git', 'merge-base', '--is-ancestor', 'abcdef0123456789abcdef0123456789abcdef01', 'refs/remotes/origin/main'], calls)
        with self.assertRaisesRegex(SystemExit, 'not on origin/main'):
            self.run_with(1)

    def test_every_target_is_built_only_from_a_commit_on_main(self):
        original = (staging.subprocess.run, staging.ssh, staging.source_archive)
        touched = []
        staging.source_archive = lambda commit: ('abcdef0', 'abcdef0123456789abcdef0123456789abcdef01', b'')
        staging.subprocess.run = lambda command, **k: touched.append(command[0]) or type('Done', (), {'returncode': 1 if 'merge-base' in command else 0, 'stderr': b''})()
        staging.ssh = lambda host, script, **k: touched.append('ssh')
        try:
            for target in ('server', 'edge', 'relay'):
                with self.assertRaisesRegex(SystemExit, 'not on origin/main'):
                    staging.build('HEAD', target)
        finally:
            staging.subprocess.run, staging.ssh, staging.source_archive = original
        self.assertEqual(set(touched), {'git'})  # nothing was copied to or built on the staging host

    def test_an_edge_or_relay_image_off_main_is_refused_before_anything_changes(self):
        from unittest.mock import patch

        def refuse(image):
            raise SystemExit(f'{image} is not on origin/main')
        remote = []
        for deploy in (staging.edge, staging.relay):
            with patch.object(staging, 'image_revision', refuse), patch.object(staging, 'remote', lambda *a, **k: remote.append(a)), \
                    patch.object(staging, 'ssh', lambda host, script, **k: 'paperboat-image:old' if 'previous-image' in script else ''), \
                    patch.object(staging, 'sql', lambda *a: remote.append(a)), patch.object(staging, 'api_url', lambda: 'https://stg.example.test'), \
                    patch.object(staging, 'domain', lambda: 'stg.example.test'):
                with self.assertRaisesRegex(SystemExit, 'not on origin/main'):
                    deploy('paperboat-image:branch')
        self.assertEqual(remote, [])

    def test_a_rollback_to_the_image_run_immediately_before_skips_the_main_check_loudly(self):
        from unittest.mock import patch
        import contextlib, io as stdio
        checked, written = [], []

        def ssh(host, script, **k):
            if script.startswith('cat ') and 'previous-image' in script:
                return 'paperboat-relay:old\n'
            if script.startswith('docker inspect'):
                return 'paperboat-relay:new\n'
            written.append(script)
            return ''
        err = stdio.StringIO()
        with patch.object(staging, 'ssh', ssh), patch.object(staging, 'image_revision', checked.append), contextlib.redirect_stderr(err):
            staging.checked_image('paperboat-relay:old', 'pb-stg-relay')
            self.assertEqual(checked, [])
            self.assertIn('NOT checked against origin/main', err.getvalue())
            self.assertEqual(written, ['echo paperboat-relay:new > ~/' + staging.DIR + '/pb-stg-relay.previous-image'])
            staging.checked_image('paperboat-relay:other', 'pb-stg-relay')
            self.assertEqual(checked, ['paperboat-relay:other'])

    def test_up_refuses_an_image_without_a_main_revision(self):
        original = staging.ssh, staging.subprocess.run
        staging.ssh = lambda host, script, **k: ''
        staging.subprocess.run = lambda command, **k: type('Done', (), {'returncode': 1 if 'merge-base' in command else 0})()
        try:
            with self.assertRaisesRegex(SystemExit, 'revision unknown'):
                staging.up('paperboat-server:stg-x')
        finally:
            staging.ssh, staging.subprocess.run = original


class MigrationSetTest(unittest.TestCase):
    FILES = {1: 'aa', 2: 'bb', 4: 'dd'}

    def check(self, applied, recorded):
        """applied: goose versions on staging; recorded: {version: sha256} written when they were applied."""
        original = staging.sql, staging.main_migrations
        staging.sql = lambda statement: ('\n'.join(map(str, applied)) if 'goose_db_version' in statement
                                        else '\n'.join(f'{v}|{h}' for v, h in recorded.items()))
        staging.main_migrations = lambda revision: self.FILES
        try:
            staging.require_main_migrations('abcdef0123456789abcdef0123456789abcdef01')
        finally:
            staging.sql, staging.main_migrations = original

    def test_the_applied_set_must_equal_mains_set_exactly(self):
        self.check([1, 2, 4], self.FILES)
        with self.assertRaisesRegex(SystemExit, r'not on main \[3\], missing \[\]'):
            self.check([1, 2, 3, 4], {**self.FILES, 3: 'cc'})
        with self.assertRaisesRegex(SystemExit, r'not on main \[\], missing \[4\]'):
            self.check([1, 2], self.FILES)

    def test_a_number_reused_with_other_contents_is_refused(self):
        # the 2026-11-18 incident: a branch's 2 was applied, main then reused the number for another file
        with self.assertRaisesRegex(SystemExit, r'changed or unrecorded \[2\]'):
            self.check([1, 2, 4], {**self.FILES, 2: 'branch'})
        with self.assertRaisesRegex(SystemExit, r'changed or unrecorded \[4\]'):
            self.check([1, 2, 4], {1: 'aa', 2: 'bb'})

    def test_hashes_are_recorded_only_for_versions_not_yet_recorded_and_a_missing_table_refuses(self):
        original = staging.sql, staging.main_migrations
        statements = []
        def sql(statement):
            statements.append(statement)
            return {'to_regclass': 't', 'SELECT version FROM': '1', 'goose_db_version': '1\n2'}.get(next((k for k in ('to_regclass', 'SELECT version FROM', 'goose_db_version') if k in statement), ''), '')
        staging.sql, staging.main_migrations = sql, lambda revision: self.FILES
        try:
            staging.record_migration_hashes('rev')
            self.assertIn("VALUES (2,'bb')", statements[-1])
            staging.sql = lambda statement: 'f'
            with self.assertRaisesRegex(SystemExit, 'migration-hash table is missing'):
                staging.record_migration_hashes('rev')
        finally:
            staging.sql, staging.main_migrations = original

    def test_main_migrations_reads_the_versions_main_holds_at_a_commit(self):
        files = staging.main_migrations('origin/main')
        self.assertEqual(len(files[1]), 64)
        self.assertGreaterEqual(max(files), 453)
        self.assertEqual(files[453], hashlib.sha256(subprocess.run(
            ['git', 'show', 'origin/main:server/internal/db/migrations/453_policy_ignores_route_preview_service_topics.sql'],
            capture_output=True, check=True, cwd=staging.REPO).stdout).hexdigest())

    def test_reset_refuses_an_image_that_is_not_on_main_before_touching_the_database(self):
        original = staging.ssh, staging.subprocess.run, staging.remote, staging.existing_image
        calls = []
        staging.existing_image = lambda: 'paperboat-server:stg-x'
        staging.ssh = lambda host, script, **k: 'abcdef0123456789abcdef0123456789abcdef01'
        staging.remote = lambda script, **k: calls.append(script) or ''
        staging.subprocess.run = lambda command, **k: type('Done', (), {'returncode': 1 if 'merge-base' in command else 0})()
        try:
            with self.assertRaisesRegex(SystemExit, 'not on origin/main'):
                staging.reset()
        finally:
            staging.ssh, staging.subprocess.run, staging.remote, staging.existing_image = original
        self.assertFalse([c for c in calls if 'DROP DATABASE' in c or 'migrate' in c])


class SeedAuthorityTest(unittest.TestCase):
    def test_session_is_private_random_persistent_and_only_hashes_reach_database(self):
        original = staging.remote, staging.sql
        authorities = []
        try:
            for _ in range(2):
                with tempfile.TemporaryDirectory() as root:
                    Path(root, 'secrets').mkdir()
                    statements = []
                    def remote(script, **kwargs):
                        return subprocess.check_output(['sh', '-c', script], cwd=root, text=True)
                    staging.remote, staging.sql = remote, statements.append
                    with contextlib.redirect_stdout(io.StringIO()):
                        staging.seed()
                        staging.seed()
                    path = Path(root, '.fixture-auth.json')
                    self.assertEqual(path.stat().st_mode & 0o777, 0o600)
                    authority = json.loads(path.read_text())
                    authorities.append(authority)
                    self.assertEqual(staging.fixture_credentials(), authority)
                    sql = '\n'.join(statements)
                    for key, value in authority.items():
                        self.assertGreaterEqual(len(value), 48)
                        self.assertNotIn(value, sql)
                        self.assertIn(hashlib.sha256(value.encode()).hexdigest(), sql)
            self.assertNotEqual(authorities[0], authorities[1])
        finally:
            staging.remote, staging.sql = original


class RegistrationTest(unittest.TestCase):
    def register(self, function, image, running=None, written=None):
        from unittest.mock import patch
        statements, commands = [], []
        def remote(command, stdin=None, **kwargs):
            commands.append(command)
            if written is not None and stdin is not None:
                written[command.rsplit(' ', 1)[1]] = stdin
            if command.startswith('ip -4 route get'):
                return '1.1.1.1 via 10.0.0.1 dev eth0 src 10.0.0.7 uid 1001\n    cache\n'
            # Answer each remote command the way a real host does (edge() inspects the server network and its own container).
            if "{{range $name" in command:
                return 'testnet\n'
            if "{{json .NetworkSettings.Networks}}" in command:
                return '{"testnet":{"IPAddress":"10.0.0.5"}}'
            if command.startswith('python3 -c '):
                return running(command) if running else '\n'
            return '{"keys":[]}'
        def sql(statement):
            statements.append(statement)
            return 't' if statement.startswith('SELECT') else ''
        with patch.object(staging, 'remote', remote), patch.object(staging, 'sql', sql), \
                patch.object(staging, 'image_revision', lambda image: 'c' * 40), \
                patch.object(staging, 'read_remote_env', lambda *_: {'PAPERBOAT_ENCRYPTION_KEY': 'test-key'}), \
                patch.object(staging, 'domain', lambda: 'stg.example.test'), patch.object(staging, 'api_url', lambda: 'https://vantage-b.stg.example.test:18443'):
            function(image)
        return statements, commands

    def test_carrier_certificate_pin_is_the_public_key_hash_of_an_ed25519_certificate_for_the_host(self):
        from cryptography import x509
        from cryptography.hazmat.primitives import serialization
        from cryptography.hazmat.primitives.asymmetric import ed25519
        cert_pem, key_pem, pin = staging.carrier_certificate(f'{staging.REGION}.stg.example.test')
        cert = x509.load_pem_x509_certificate(cert_pem.encode())
        spki = cert.public_key().public_bytes(serialization.Encoding.DER, serialization.PublicFormat.SubjectPublicKeyInfo)
        self.assertEqual(pin, hashlib.sha256(spki).hexdigest())
        self.assertIsInstance(cert.public_key(), ed25519.Ed25519PublicKey)
        self.assertEqual(cert.extensions.get_extension_for_class(x509.SubjectAlternativeName).value.get_values_for_type(x509.DNSName), [f'{staging.REGION}.stg.example.test'])

    def test_relay_is_registered_as_a_relay_on_a_public_range_tcp_port_and_replaces_only_its_own_install(self):
        statements, commands = self.register(staging.relay, 'paperboat-relay:stg-test')
        joined = '\n'.join(statements)
        self.assertIn("scope_id='usr_staging' AND capability='relay'", statements[0])
        self.assertIn("ARRAY['relay'],ARRAY['derp_quic','derp_wss']", joined)
        self.assertIn(f"'{staging.REGION}.stg.example.test',{staging.RELAY_TCP_PORT},{staging.RELAY_QUIC_PORT}", joined)
        self.assertIn("'usr_staging','relay','self-hosted-only'", joined)
        self.assertNotIn('control_usage_verification_keys', joined)
        self.assertTrue(10000 <= staging.RELAY_TCP_PORT <= 59999 and 10000 <= staging.RELAY_QUIC_PORT <= 59999 and staging.RELAY_TCP_PORT != staging.RELAY_QUIC_PORT)
        run = commands[-1]
        self.assertIn(f'-p {staging.RELAY_TCP_PORT}:{staging.RELAY_TCP_PORT} ', run)
        self.assertIn(f'-wss-listen 0.0.0.0:{staging.RELAY_TCP_PORT}', run)
        self.assertIn('-issuer https://vantage-b.stg.example.test:18443', run)

    def test_edge_replaces_only_its_own_install_so_a_relay_survives_it(self):
        statements, _ = self.register(staging.edge, 'paperboat-edge:stg-test')
        joined = '\n'.join(statements)
        # Since 630297d61 the edge is a managed node: it registers itself and deletes no self-hosted install.
        self.assertIn('INSERT INTO control_tunnel_nodes', joined)
        self.assertIn("public_ingress_ipv4='10.0.0.5'", joined)
        self.assertNotIn('DELETE FROM paperboat.selfhost_installations', joined)
        self.assertNotIn("capability='relay'", joined)


class EdgePublicPortsTest(unittest.TestCase):
    register = RegistrationTest.register

    def run_edge(self, second=False, idle=None, host_web=None):
        from unittest.mock import patch
        written = {}
        with patch.dict(os.environ, {'STAGING_PUBLIC_TCP_IDLE_SECONDS': idle or '', 'STAGING_EDGE_HOST_WEB': host_web or ''}):
            _, commands = self.register(lambda image: staging.edge(image, second), 'paperboat-edge:stg-test', written=written)
        run = next(c for c in commands if c.startswith('docker run '))
        return re.findall(r' -p (\S+)', run), json.loads(written['edge-b/deployment.json' if second else 'edge/deployment.json'])

    def test_only_the_first_edge_holds_the_hosts_web_ports_and_public_tcp_ports(self):
        self.assertEqual(self.run_edge()[0], ['18445:18445', '18448:18448/udp', '18446:443', '18447:18447',
                                              '443:443', '80:18447', '10.0.0.7:10000-10049:10000-10049'])
        low, high = map(int, staging.EDGE_PUBLIC_TCP_PORTS.split('-'))
        self.assertTrue(10000 <= low <= high <= 59999 and high < staging.PORT)
        self.assertEqual(self.run_edge(second=True)[0], ['18455:18455', '18458:18458/udp', '18456:443', '18457:18457'])

    def test_host_web_ports_can_be_left_to_another_service_and_the_rest_stays_published(self):
        from unittest.mock import patch
        self.assertEqual(self.run_edge(host_web='0')[0], ['18445:18445', '18448:18448/udp', '18446:443', '18447:18447',
                                                          '10.0.0.7:10000-10049:10000-10049'])
        self.assertEqual(self.run_edge(host_web='1')[0], self.run_edge()[0])
        self.assertEqual(self.run_edge(second=True, host_web='0')[0], self.run_edge(second=True)[0])
        for bad in ('no', 'false', '2'):
            with patch.dict(os.environ, {'STAGING_EDGE_HOST_WEB': bad}), \
                    patch.object(staging, 'remote', side_effect=AssertionError('host touched')):
                with self.assertRaisesRegex(SystemExit, 'STAGING_EDGE_HOST_WEB'):
                    staging.edge('paperboat-edge:stg-test')

    def test_the_unchanged_check_covers_a_change_of_the_web_ports(self):
        from unittest.mock import patch
        with patch.dict(os.environ, {'STAGING_EDGE_HOST_WEB': '0'}):
            without = self.register(staging.edge, 'paperboat-edge:stg-test')[1]
        labels = [shlex.split(next(c for c in commands if c.startswith('docker run '))) for commands in
                  (without, self.register(staging.edge, 'paperboat-edge:stg-test')[1])]
        first, second = (argv[argv.index('--label') + 1] for argv in labels)
        self.assertNotEqual(first, second)

    def test_the_idle_limit_is_written_only_when_set_and_a_bad_one_is_refused_before_the_host_is_touched(self):
        from unittest.mock import patch
        self.assertNotIn('public_tcp_idle_timeout', self.run_edge()[1])
        for second in (False, True):
            self.assertEqual(self.run_edge(second, idle='120')[1]['public_tcp_idle_timeout'], 120_000_000_000)
        for bad in ('59', '86401', '2m', '-1', '\u00b2'):
            with patch.dict(os.environ, {'STAGING_PUBLIC_TCP_IDLE_SECONDS': bad}), \
                    patch.object(staging, 'remote', side_effect=AssertionError('host touched')):
                with self.assertRaisesRegex(SystemExit, 'STAGING_PUBLIC_TCP_IDLE_SECONDS'):
                    staging.edge('paperboat-edge:stg-test')

    def test_the_unchanged_check_covers_the_published_ports(self):
        """Runs edge()'s real host-side digest program against a fake `docker inspect` of what the last run started."""
        from unittest.mock import patch
        written = {}
        first = self.register(staging.edge, 'paperboat-edge:stg-test', written=written)[1]
        argv = shlex.split(next(c for c in first if c.startswith('docker run ')))
        label = argv[argv.index('--label') + 1].split('=', 1)[1]

        def host(labels):
            def running(command):
                with tempfile.TemporaryDirectory() as root:
                    Path(root, 'edge').mkdir()
                    for name in ('deployment.json', 'runtime.credential'):
                        Path(root, 'edge', name).write_text(written['edge/' + name])
                    inspect = json.dumps([{'Config': {'Image': 'paperboat-edge:stg-test', 'Labels': labels}, 'State': {'Running': True}}])
                    fake = f'import subprocess\nsubprocess.check_output=lambda *a,**k:{inspect!r}.encode()\n'
                    return subprocess.check_output([sys.executable, '-c', fake + shlex.split(command)[2]], cwd=root, text=True)
            return running

        def started(labels):
            commands = self.register(staging.edge, 'paperboat-edge:stg-test', running=host(labels))[1]
            return any(c.startswith('docker run ') for c in commands)

        # The same inputs keep the process; a container started without exactly these ports is replaced.
        with patch.object(staging.secrets, 'token_urlsafe', lambda *_: written['edge/runtime.credential']):
            self.assertFalse(started({'pb.publish': label}))
            for labels in ({}, None, {'pb.publish': '18446:443'}):
                self.assertTrue(started(labels), labels)

    def test_each_edge_registers_its_own_installation_so_neither_takes_the_others_credential(self):
        installs = []
        for second in (False, True):
            statements = self.register(lambda image: staging.edge(image, second), 'paperboat-edge:stg-test')[0]
            node = next(s for s in statements if s.startswith('INSERT INTO control_tunnel_nodes'))
            row = next(s for s in statements if s.startswith('INSERT INTO selfhost_installations'))
            install, node_id = re.search(r"VALUES\('([^']+)','([^']+)'", row).groups()
            self.assertIn(f"VALUES('{node_id}','{install}',", node)
            self.assertIn('edge_pool=excluded.edge_pool', node)  # a node registered under the shared pool moves
            installs.append((install, node_id))
        self.assertEqual(installs, [('stg_managed_pool', 'stg_managed_edge'), ('stg_managed_pool_b', 'stg_managed_edge_b')])


class CertificateEnvironmentTest(unittest.TestCase):
    def test_staging_domains_have_a_complete_certificate_runtime_confined_to_staging(self):
        import shlex
        from unittest.mock import patch
        prod = {"PAPERBOAT_CERTIFICATES_DNS_ZONE_ID": "test-zone", staging.DNS_ENV: "dns-test-token"}
        existing = {"PAPERBOAT_WORKOS_CLIENT_ID": "client-test", "PAPERBOAT_WORKOS_API_KEY": "workos-test"}
        with (
            patch.object(staging, "api_url", return_value="https://api.stg.example.test"),
            patch.object(staging, "domain", return_value="stg.example.test"),
            patch.object(staging, "new_acme_key", return_value="test-signer"),
        ):
            values = dict(item.split("=", 1) for item in shlex.split(staging.build_env(existing, prod)))
            self.assertEqual(values["PAPERBOAT_CERTIFICATES_ENABLED"], "true")
            self.assertEqual(values["PAPERBOAT_PREVIEW_BASE_DOMAIN"], values["PAPERBOAT_TUNNEL_BASE_DOMAIN"])
            self.assertNotEqual(values["PAPERBOAT_PREVIEW_BASE_DOMAIN"], values["PAPERBOAT_RUNTIME_BASE_DOMAIN"])
            self.assertNotEqual(values["PAPERBOAT_PREVIEW_BASE_DOMAIN"], "api.stg.example.test")
            self.assertEqual(values["PAPERBOAT_CERTIFICATES_CHALLENGE_ZONE"], "acme.stg.example.test")
            self.assertEqual(values["PAPERBOAT_CERTIFICATES_DNS_WRITE_BASE"], "stg.example.test")
            self.assertEqual(values["PAPERBOAT_CERTIFICATES_DNS_ZONE_ID"], "test-zone")
            self.assertEqual(values["PAPERBOAT_CERTIFICATES_PUBLIC_DNS_ZONE_ID"], "test-zone")
            self.assertEqual(values[staging.CERT_DISTRIBUTION_ENV], values["PAPERBOAT_EDGE_CONTROL_CREDENTIAL"])
            self.assertGreaterEqual(len(values[staging.CERT_MASTER_ENV]), 32)
            again = dict(item.split("=", 1) for item in shlex.split(staging.build_env(values, prod)))
            self.assertEqual(again[staging.CERT_MASTER_ENV], values[staging.CERT_MASTER_ENV])
            self.assertEqual(again[staging.CERT_DISTRIBUTION_ENV], values[staging.CERT_DISTRIBUTION_ENV])


if __name__ == '__main__':
    unittest.main()
