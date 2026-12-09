import os
import io
from contextlib import redirect_stdout
import sys
import pairing_lifecycle
import json
import pathlib
from pathlib import Path
import subprocess
import tempfile
import time
import unittest
import socket
import shutil
import socketserver
import threading
from types import SimpleNamespace
from unittest.mock import patch
import uninstall_inventory

from install_path import windows_executable
from uninstall_inventory import retained
from pairing_fault import PairingFaultProxy

HERE = pathlib.Path(__file__).resolve().parent



class PairingTerminal(unittest.TestCase):
    def test_pair_has_foreground_controlling_terminal(self):
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'approval.py'
            script.write_text("import os\nassert os.isatty(0), 'administrator approval needs a terminal'\nwith open('/dev/tty') as terminal:\n assert os.tcgetpgrp(terminal.fileno()) == os.getpgrp()\nprint('terminal approval ready')\n")
            result = pairing_lifecycle.pair(sys.executable, [str(script)], pathlib.Path(directory), 'none', 'https://api.example.test')
            self.assertIn('terminal approval ready', result)

    def test_approval_password_is_not_echoed_and_child_is_bounded(self):
        import terminal_command
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'approval.py'
            for prompt in ('[sudo] password for device: ', 'Password:', 'Password: '):
                with self.subTest(prompt=prompt):
                    script.write_text("import sys,termios\nassert not termios.tcgetattr(0)[3] & termios.ECHO\nsys.stdout.write(" + repr(prompt) + ");sys.stdout.flush()\nassert sys.stdin.readline().rstrip('\\n') == 'fixture-secret'\nprint('approved')\n")
                    result = terminal_command.run([sys.executable, str(script)], password='fixture-secret', timeout=3)
                    self.assertEqual(0, result.returncode)
                    self.assertIn('approved', result.stdout)
                    self.assertNotIn('fixture-secret', result.stdout)
            script.write_text('import os,time\nfor fd in range(3): os.close(fd)\ntime.sleep(60)\n')
            with self.assertRaises(subprocess.TimeoutExpired):
                terminal_command.run([sys.executable, str(script)], password=None, timeout=0.1)


class PairingNetworkFault(unittest.TestCase):
    def test_cut_closes_live_tunnel_and_same_proxy_accepts_recovery(self):
        class Echo(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.settimeout(3)
                while True:
                    data = self.request.recv(128)
                    if not data:
                        return
                    self.request.sendall(data)

        class Server(socketserver.ThreadingTCPServer):
            daemon_threads = True

        server = Server(('127.0.0.1', 0), Echo)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        proxy = PairingFaultProxy(*server.server_address)
        def connect(target):
            connection = socket.create_connection(proxy.address, timeout=3)
            connection.sendall(('CONNECT ' + target + ' HTTP/1.1\r\n\r\n').encode())
            response = bytearray()
            while not response.endswith(b'\r\n\r\n'):
                value = connection.recv(1)
                if not value:
                    connection.close()
                    raise EOFError('proxy closed before its CONNECT response')
                response.extend(value)
            return connection, bytes(response)

        try:
            with self.subTest('endpoint denial'):
                connection, response = connect('other.example.test:443')
                with connection:
                    self.assertIn(b'403 Forbidden', response)
            connection, response = connect(proxy.authority)
            with connection:
                self.assertIn(b'200 Connection Established', response)
                connection.sendall(b'fixture-before-cut')
                self.assertEqual(connection.recv(128), b'fixture-before-cut')
                self.assertEqual(proxy.cut(), 1)
                self.assertEqual(connection.recv(128), b'')
            connection, response = connect(proxy.authority)
            with connection:
                self.assertIn(b'200 Connection Established', response)
                connection.sendall(b'fixture-after-cut')
                self.assertEqual(connection.recv(128), b'fixture-after-cut')
        finally:
            proxy.close()
            server.shutdown()
            server.server_close()
            thread.join(timeout=3)


class PFFirewallInventory(unittest.TestCase):
    def test_empty_anchor_names_are_not_rules_and_query_errors_fail(self):
        anchors = '000.paperboat-machineguard\n000.paperboat-second\nforeign\n'
        responses = {}
        for name in ['000.paperboat-machineguard', '000.paperboat-second']:
            for kind in ['rules', 'nat']:
                responses[(name, kind)] = ''

        def run(arguments):
            if arguments == ['/sbin/pfctl', '-a', 'com.apple', '-s', 'Anchors']:
                return subprocess.CompletedProcess(arguments, 0, anchors, '')
            name, kind = arguments[2].removeprefix('com.apple/'), arguments[4]
            value = responses[(name, kind)]
            return subprocess.CompletedProcess(arguments, int(value is None), value or '', '')

        with patch.object(uninstall_inventory, 'run', run):
            self.assertEqual(uninstall_inventory.darwin_pf_rule_count(), 0)
            responses[('000.paperboat-machineguard', 'rules')] = 'block drop quick on lo0 all\n'
            responses[('000.paperboat-second', 'nat')] = 'rdr pass on lo0 inet proto tcp to any -> 127.0.0.1\n'
            self.assertEqual(uninstall_inventory.darwin_pf_rule_count(), 2)
            responses[('000.paperboat-second', 'nat')] = None
            with self.assertRaises(RuntimeError):
                uninstall_inventory.darwin_pf_rule_count()


class UninstallInventoryPreservation(unittest.TestCase):
    @staticmethod
    def inventory_with_other_os_state_clean(account, paths, platform='Linux'):
        # Only unrelated OS metadata is simulated. Ownership checks read actual
        # fixture files at the same inventory boundary used on real devices.
        real_glob = uninstall_inventory.glob.glob
        def run(arguments):
            absent_secret = arguments[0] == 'sudo' and 'security' in arguments
            return subprocess.CompletedProcess(arguments, 44 if absent_secret else 0,
                                               'COMMAND\n' if arguments[:2] == ['ps', '-axo'] else '', '')

        fixture = pathlib.Path(account.pw_dir).parent

        def path(value):
            # The host running the tests may hold real Paperboat state (build host runs pbh): any path outside the
            # fixture that the test does not map reads as absent, so the result never depends on the host.
            if str(value) in paths:
                return paths[str(value)]
            value = pathlib.Path(value)
            inside = not value.is_absolute() or value == fixture or fixture in value.parents
            return value if inside else fixture / 'absent-host-path' / value.relative_to('/')

        def glob(pattern):
            parent = str(pathlib.Path(pattern).parent)
            return real_glob(str(paths[parent] / pathlib.Path(pattern).name)) if parent in paths else []

        trust = SimpleNamespace(get_ca_certs=lambda: [])
        with patch.object(uninstall_inventory, 'run', run), \
             patch.object(uninstall_inventory, 'Path', path), \
             patch.object(uninstall_inventory.glob, 'glob', glob), \
             patch.object(uninstall_inventory.ssl, 'create_default_context', return_value=trust), \
             patch.object(uninstall_inventory.os, 'uname', return_value=SimpleNamespace(sysname=platform)):
            return uninstall_inventory.inventory(account, pathlib.Path(account.pw_dir) / 'Inbox')

    def test_inventory_counts_only_owned_system_and_user_manual_pages(self):
        for location in ('system', 'user'):
            for owned in (False, True):
                with self.subTest(location=location, owned=owned), tempfile.TemporaryDirectory() as directory:
                    root = pathlib.Path(directory)
                    home = root / 'home'
                    system = root / 'system-man1'
                    section = system if location == 'system' else home / '.local/share/man/man1'
                    section.mkdir(parents=True)
                    page = section / 'pb-personal.1'
                    marker = b'.\\" Paperboat managed manual v1\n'
                    content = (marker if owned else b'') + b'synthetic manual fixture\n'
                    page.write_bytes(content)
                    hosts = root / 'hosts'
                    hosts.write_bytes(b'127.0.0.1 localhost\n')
                    account = SimpleNamespace(pw_dir=str(home), pw_uid=65432, pw_name='fixture')
                    leftovers = self.inventory_with_other_os_state_clean(
                        account, {'/etc/hosts': hosts, '/usr/local/share/man/man1': system})
                    self.assertEqual(bool(leftovers), owned, 'manual inventory ignored ownership')
                    self.assertEqual(page.read_bytes(), content, 'inventory changed a manual page')

    def test_inventory_finds_legacy_ssh_blocks_but_not_unowned_comments(self):
        for kind in ('legacy', 'include', 'unowned'):
            with self.subTest(kind=kind), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                home = root / 'home'
                ssh = home / '.ssh/config'
                ssh.parent.mkdir(parents=True)
                contents = {
                    'legacy': b'# BEGIN paperboat-managed-ssh-v1\nHost fixture\n# END paperboat-managed-ssh-v1\n',
                    'include': b'Include "paperboat_config" # paperboat-managed-ssh-include-v1\n',
                    'unowned': b'# Discuss paperboat-managed-ssh-include-v1\nHost fixture\n',
                }[kind]
                ssh.write_bytes(contents)
                hosts = root / 'hosts'
                hosts.write_bytes(b'127.0.0.1 localhost\n')
                account = SimpleNamespace(pw_dir=str(home), pw_uid=65432, pw_name='fixture')
                leftovers = self.inventory_with_other_os_state_clean(account, {'/etc/hosts': hosts})
                self.assertEqual(bool(leftovers), kind != 'unowned', 'SSH inventory ignored ownership')
                self.assertEqual(ssh.read_bytes(), contents, 'inventory changed SSH configuration')


    def test_preserved_inbox_does_not_hide_owned_state_or_symlinks(self):
        with tempfile.TemporaryDirectory() as directory:
            owned = pathlib.Path(directory) / "product"
            inbox = owned / "received" / "inbox"
            inbox.mkdir(parents=True)
            (inbox / "synthetic-smoke-file").write_bytes(b"fixture")
            self.assertFalse(retained(owned, inbox))
            credential = owned / "leftover-credential"
            credential.write_bytes(b"synthetic")
            self.assertTrue(retained(owned, inbox))
            credential.unlink()
            link = owned / "unexpected-link"
            link.symlink_to(inbox, target_is_directory=True)
            self.assertTrue(retained(owned, inbox))
            link.unlink()
            self.assertFalse(retained(owned, inbox))
            self.assertFalse(retained(owned / "missing", inbox))


class SmokeReceipts(unittest.TestCase):
    def setUp(self):
        settings = patch.dict(os.environ, PB_DEV_TARGETS_FILE=str(HERE / 'targets.example.json'))
        settings.start()
        self.addCleanup(settings.stop)

    def write_script(self, script, content):
        # These fixtures run the production entry point, including its source freeze.
        for name in ('snapshot_run.py', 'dev_targets.py', 'stage_fixtures.py', 'last_green.py', 'failure_triage.py', 'preview_receipt.py', 'host_sessions.py'):
            shutil.copyfile(HERE / name, script.parent / name)
        script.write_text(content)

    def test_structured_dns_failure_stays_fail_without_product_regression_claim(self):
        source = (HERE / 'smoke.sh').read_text()
        prefix, remainder = source.split('# ---------------------------------------------------------------- run', 1)
        report = remainder.split('# ---------------------------------------------------------------- report', 1)[1]
        for code, network in [('network_dns', True), ('operation_timeout', False),
                              ('operation_failed', False), ('prose', False),
                              ('success', False), ('wrong_schema', False)]:
            with self.subTest(code=code), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                results = root / 'results'
                results.mkdir()
                (results / '20200101T000000Z.json').write_text(json.dumps({
                    'expect_version': 'fixture', 'results': [{'id': 'preview-manage:linux-linux', 'status': 'PASS'}]}))
                payload = json.dumps({'schema_version': '1.0', 'ok': False, 'error': {
                    'code': code, 'category': 'unavailable_retryable', 'retryable': True,
                    'message': 'DNSError timeout network_dns PRIVATE_FIXTURE_NETWORK_TEXT'}})
                if code == 'prose':
                    payload = 'DNSError timeout network_dns PRIVATE_FIXTURE_NETWORK_TEXT'
                elif code in ('success', 'wrong_schema'):
                    value = json.loads(payload)
                    value['error']['code'] = 'network_dns'
                    if code == 'success':
                        value['ok'] = True
                    else:
                        value['schema_version'] = 'unknown'
                    payload = json.dumps(value)
                fixture = root / 'fixture.py'
                fixture.write_text('import sys\nfrom pairing_lifecycle import invoke\n'
                                   'invoke(sys.executable, "-c", ' + repr('print(' + repr(payload) + '); raise SystemExit(1)') + ', "--json")\n')
                script = root / 'smoke.sh'
                self.write_script(script, prefix + '\non() { return 0; }\nTLIST=(linux)\n' +
                                  'output=$(python3 ' + str(fixture) + ' 2>&1)\n' +
                                  'record_command_failure preview-manage:linux-linux 0 "$output"\n' + report)
                environment = dict(os.environ, PYTHONPATH=str(HERE), TMPDIR=str(root))
                result = subprocess.run(['bash', str(script), '--expect-version', 'fixture', '--targets', 'linux'],
                                        env=environment, capture_output=True, text=True, timeout=10)
                self.assertEqual(1, result.returncode)
                self.assertNotIn('PRIVATE_FIXTURE_NETWORK_TEXT', result.stdout + result.stderr)
                row = json.loads(sorted(results.glob('*.json'))[-1].read_text())['results'][0]
                self.assertEqual('FAIL', row['status'])
                if network:
                    self.assertEqual('NETWORK', row.get('triage'))
                    self.assertEqual('network_dns', row.get('failure_code'))
                    self.assertIn('network-inconclusive', result.stdout)
                    self.assertIn('--only-check preview-manage:linux-linux', result.stdout)
                    self.assertNotIn('REGRESSION preview-manage:linux-linux', result.stdout)
                    self.assertNotIn('git bisect start', result.stdout)
                else:
                    self.assertNotIn('triage', row)
                    self.assertIn('REGRESSION preview-manage:linux-linux', result.stdout)

    def test_single_check_selection_keeps_failure_and_reports_previous_green(self):
        source = (HERE / 'smoke.sh').read_text()
        prefix, remainder = source.split('# ---------------------------------------------------------------- run', 1)
        report = remainder.split('# ---------------------------------------------------------------- report', 1)[1]
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            results = root / 'results'
            results.mkdir()
            (results / '20200101T000000Z.json').write_text(json.dumps({
                'expect_version': 'dev-7a5b2e0', 'results': [
                    {'id': 'preview-manage:linux-linux', 'status': 'PASS'}]}))
            script = root / 'smoke.sh'
            self.write_script(script, prefix + r'''
on() { return 0; }
TLIST=(linux)
for check in exec-main:linux-linux preview-manage:linux-linux preview-manage:macos-macos; do
  skipped "${check%%:*}" && continue
  skipped "$check" && continue
  record "$check" FAIL 0 "controlled failure"
done
''' + report)
            result = subprocess.run(['bash', str(script), '--expect-version', 'fixture',
                                     '--targets', 'linux', '--only-check', 'preview-manage:linux-linux'],
                                    capture_output=True, text=True, timeout=10)
            self.assertEqual(1, result.returncode, result.stdout + result.stderr)
            self.assertIn('REGRESSION preview-manage:linux-linux', result.stdout)
            self.assertNotIn('exec-main:linux-linux', result.stdout)
            self.assertNotIn('preview-manage:macos-macos', result.stdout)
            self.assertIn('Build commit unavailable', result.stdout)
            current = sorted(results.glob('*.json'))[-1]
            self.assertEqual([{'id': 'preview-manage:linux-linux', 'status': 'FAIL',
                               'seconds': '0', 'detail': 'controlled failure'}],
                             json.loads(current.read_text())['results'])

    def test_configured_windows_target_needs_its_password_before_any_device_access(self):
        environment = dict(os.environ)
        environment.pop("SMOKE_WINDOWS_PASSWORD", None)
        with tempfile.TemporaryDirectory() as directory:
            config = pathlib.Path(directory) / 'targets.json'
            config.write_text(json.dumps({'smoke': {'SMOKE_WINDOWS_NAME': 'custom-windows'}}))
            environment['PB_DEV_TARGETS_FILE'] = str(config)
            for targets in ("custom-windows", "linux,custom-windows"):
                with self.subTest(targets=targets):
                    result = subprocess.run(
                        ["bash", str(HERE / "smoke.sh"), "--expect-version", "fixture", "--targets", targets],
                        env=environment, capture_output=True, text=True, timeout=5)
                    self.assertEqual(result.returncode, 2)
                    self.assertIn("export SMOKE_WINDOWS_PASSWORD", result.stderr)

    def test_exec_failure_retains_private_diagnostics_without_leaking_output(self):
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            script = root / 'smoke.sh'
            self.write_script(script, prefix + r'''
on() { printf 'PRIVATE_FAILURE_DETAIL\nrc=7\n'; }
test_exec macos
exit "$FAILED"
''')
            result = subprocess.run(['bash', str(script), '--expect-version', 'fixture', '--targets', 'linux'], capture_output=True, text=True, timeout=5)
            self.assertEqual(1, result.returncode)
            self.assertNotIn('PRIVATE_FAILURE_DETAIL', result.stdout + result.stderr)
            files = list((root / 'results/diagnostics').glob('*'))
            self.assertEqual(1, len(files), 'failed exec discarded its actual error')
            self.assertEqual(0o600, files[0].stat().st_mode & 0o777)
            self.assertEqual('PRIVATE_FAILURE_DETAIL\nrc=7', files[0].read_text())

    def test_terminal_removes_only_its_exact_session_and_preserves_primary_failure(self):
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        for terminal_exit, fault in [(0, ""), (7, ""), (0, "failed_delete"), (0, "foreign_ack")]:
            with self.subTest(terminal_exit=terminal_exit, fault=fault), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                state = root / "state.json"
                state.write_text(json.dumps({"sessions": [], "mutations": []}))
                pb = root / "pb"
                pb.write_text(SESSION_PB_FIXTURE)
                pb.chmod(0o700)
                harness = root / "boundary.py"
                harness.write_text(SESSION_BOUNDARY_FIXTURE)
                script = root / "smoke.sh"
                self.write_script(script, prefix + r'''
HERE="$SUITE_DIR"
PB_LINUX="$FIXTURE_PB"
on() {
  shift
  case "$*" in
    python3*term.py*) REMOTE_COMMAND="$*" python3 "$BOUNDARY" terminal ;;
    python3*session_cleanup.py*) REMOTE_COMMAND="$*" python3 "$BOUNDARY" cleanup ;;
    *) cat >/dev/null ;;
  esac
}
test_terminal linux
exit "$FAILED"
''')
                result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                    env=dict(os.environ, SUITE_DIR=str(HERE), FIXTURE_PB=str(pb), BOUNDARY=str(harness),
                             FIXTURE_STATE=str(state), TERMINAL_EXIT=str(terminal_exit), SESSION_FAULT=fault),
                    capture_output=True, text=True, timeout=15)
                self.assertEqual(result.returncode, int(bool(terminal_exit or fault)), result.stdout + result.stderr)
                self.assertIn('cleanup-terminal:linux', result.stdout)
                final = json.loads(state.read_text())
                self.assertEqual([x['id'] for x in final['sessions'] if x['id'] != 'session_owned'],
                                 ['session_foreign', 'session_default'])
                if fault:
                    self.assertIn('FAIL', result.stdout)
                else:
                    self.assertNotIn('session_owned', [x['id'] for x in final['sessions']])
                    self.assertIn('delete:session_owned', final['mutations'])
                self.assertNotIn('PRIVATE_SESSION_DETAIL', result.stdout + result.stderr)

    def test_preview_stops_its_exact_lease_and_cleanup_failure_fails_run(self):
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        for stop_exit, stop_id, stop_state, create_exit in [(0, "preview_owned", "stopped", 0), (7, "preview_owned", "stopped", 0),
                                                              (0, "preview_other", "stopped", 0), (0, "preview_owned", "ready", 0),
                                                              (0, "preview_owned", "stopped", 7)]:
            with self.subTest(stop_exit=stop_exit, stop_id=stop_id, stop_state=stop_state, create_exit=create_exit), tempfile.TemporaryDirectory() as directory:
                root = pathlib.Path(directory)
                curl = root / 'curl'
                curl.write_text('#!/bin/sh\necho pv-owned\n')
                curl.chmod(0o700)
                script = root / 'smoke.sh'
                self.write_script(script, prefix + '\nHERE=' + str(HERE) + r'''
RUN_ID=owned
on() {
  shift
  case "$*" in
    *'preview stop '*)
      printf '%s' "$*" > "$STOP_COMMAND"
      printf '{"schema":"paperboat.preview-tunnel/v1","kind":"preview_lease","id":"%s","state":"%s"}\n' "$STOP_ID" "$STOP_STATE"
      return "$STOP_EXIT" ;;
    *'--background'*)
      printf '%s\n' '{"schema":"paperboat.preview-tunnel/v1","kind":"preview_lease","id":"preview_owned","endpoint":"https://preview.example.test","state":"ready"}'
      return "$CREATE_EXIT" ;;
    *) return 0 ;;
  esac
}
test_preview linux
exit "$FAILED"
''')
                stopped = root / 'stop-command'
                result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                        env=dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                                                 STOP_COMMAND=str(stopped), STOP_EXIT=str(stop_exit), STOP_ID=stop_id, STOP_STATE=stop_state, CREATE_EXIT=str(create_exit)),
                                        capture_output=True, text=True, timeout=10)
                self.assertTrue(stopped.exists(), 'preview lease was left active')
                self.assertIn('preview stop preview_owned --json', stopped.read_text())
                self.assertEqual(result.returncode, int(stop_exit != 0 or stop_id != "preview_owned" or stop_state != "stopped" or create_exit != 0), result.stdout + result.stderr)
                self.assertIn('preview:linux', result.stdout)

    def test_two_containers_on_one_docker_host_are_not_a_two_host_transfer(self):
        # transfer-manage and transfer-resume interrupt a transfer in flight; between two containers on one
        # Docker host it ends first, so they wait for two real hosts. Devices on different hosts still run.
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            self.write_script(script, prefix + '\nsame_ct_host a b && echo same-ab\nsame_ct_host a c || echo split-ac\n'
                              'same_ct_host a d || echo real-ad\n')
            result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                    env=dict(os.environ, SMOKE_CT_MAP='a=h1:ct1,b=h1:ct2,c=h2:ct3'),
                                    capture_output=True, text=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn('same-ab', result.stdout)
            self.assertIn('split-ac', result.stdout)
            self.assertIn('real-ad', result.stdout)

    def test_session_limit_is_judged_by_the_receipt_session_limit_py_prints(self):
        # session_limit.py (0e712b6b) prints opened/closed_not_counted/reopened_after_close; the suite still
        # asserted the old limit/clear_message keys and recorded a passing run as FAIL.
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        receipt = ('{"check": "session-limit", "target": "linux", "status": "PASS", "opened": %d, '
                   '"closed_not_counted": true, "reopened_after_close": 5, "max_open_seconds": 3.5}')
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            self.write_script(script, prefix + '\nTLIST=(linux)\nstage_terminal_fixtures() { return 0; }\n'
                              'on() { printf %s "$FAKE_RECEIPT"; }\ntest_device_application session-limit session_limit.py\n')
            for opened, expected in ((25, 'session-limit:linux PASS'), (7, 'session-limit:linux FAIL')):
                result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                        env=dict(os.environ, FAKE_RECEIPT=receipt % opened),
                                        capture_output=True, text=True, timeout=30)
                self.assertIn(expected.split()[0], result.stdout, result.stdout + result.stderr)
                self.assertRegex(result.stdout, r'session-limit:linux\s+' + expected.split()[1], result.stdout)

    def test_update_crossbuild_checks_readiness_after_a_slow_update(self):
        # Under load `pb update` itself can outlast the readiness budget; a build that is ready when the update
        # returns must still pass (build host, load 78: "not ready ... never checked" on a ready fake).
        with tempfile.TemporaryDirectory() as directory:
            home = pathlib.Path(directory)
            pb = home / 'pb'
            pb.write_text(r"""#!/bin/sh
case "$1" in
  --version) printf '{"ok":true,"data":{"version":"%s"}}' "$(cat "$HOME/installed")" ;;
  update) sleep 2; cat "$3" > "$HOME/installed"; printf '{"ok":true,"data":{"version":"%s"}}' "$(cat "$HOME/installed")" ;;
  ping) exit 0 ;;
  doctor) printf '{"ok":true,"data":{"overall":"healthy","checks":[{"code":"machine_guard_version","status":"pass"}]}}' ;;
esac
""")
            pb.chmod(0o755)
            (home / 'installed').write_text('v1')
            for name, version in (('prev', 'v1'), ('cur', 'v2')):
                (home / name).write_text(version)
            command = [sys.executable, str(HERE / 'update_crossbuild.py'), '--previous', str(home / 'prev'), '--previous-version', 'v1',
                       '--current', str(home / 'cur'), '--current-version', 'v2', '--ping-target', 'peer']
            result = subprocess.run(command, env=dict(os.environ, HOME=str(home), PAPERBOAT_SMOKE_PB=str(pb), PAPERBOAT_SMOKE_READY_SECONDS='1'),
                                    capture_output=True, text=True, timeout=60, cwd=str(HERE))
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)

    def test_update_crossbuild_needs_both_directions_ready_with_a_matched_guard(self):
        # update_crossbuild.py switches N-1 -> N -> N-1 with `pb update --from FILE --force`; each end must
        # report the target version, a healthy doctor and a passing machine_guard_version check.
        with tempfile.TemporaryDirectory() as directory:
            home = pathlib.Path(directory)
            pb = home / 'pb'
            pb.write_text(r"""#!/bin/sh
state="$HOME/installed"
case "$1" in
  --version) printf '{"ok":true,"data":{"version":"%s"}}' "$(cat "$state")" ;;
  update) shift; file=$2; cat "$file" > "$state"; printf '{"ok":true,"data":{"version":"%s"}}' "$(cat "$state")" ;;
  ping) [ -f "$HOME/bad-ping" ] && exit 1; exit 0 ;;
  doctor) guard=pass; [ -f "$HOME/bad-guard" ] && [ "$(cat "$state")" = v2 ] && guard=fail
          checks="{\"code\":\"machine_guard_version\",\"status\":\"$guard\"}"
          [ "$(cat "$state")" = v1 ] && checks=""   # v1 predates the guard check
          printf '{"ok":true,"data":{"overall":"healthy","checks":[%s]}}' "$checks" ;;
esac
""")
            pb.chmod(0o755)
            (home / 'installed').write_text('v1')
            for name, version in (('prev', 'v1'), ('cur', 'v2')):
                (home / name).write_text(version)
            command = [sys.executable, str(HERE / 'update_crossbuild.py'), '--previous', str(home / 'prev'), '--previous-version', 'v1',
                       '--current', str(home / 'cur'), '--current-version', 'v2']
            env = dict(os.environ, HOME=str(home), PAPERBOAT_SMOKE_PB=str(pb), PAPERBOAT_SMOKE_READY_SECONDS='6')
            good = subprocess.run(command, env=env, capture_output=True, text=True, timeout=60, cwd=str(HERE))
            self.assertEqual(good.returncode, 0, good.stdout + good.stderr)
            receipt = json.loads(good.stdout.strip().splitlines()[-1])
            self.assertTrue(receipt['status'] == 'PASS' and receipt['guard_version_matched'], good.stdout)
            self.assertEqual((home / 'installed').read_text(), 'v1')  # ends on the previous build
            (home / 'bad-guard').write_text('1')
            bad = subprocess.run(command, env=env, capture_output=True, text=True, timeout=60, cwd=str(HERE))
            self.assertNotEqual(bad.returncode, 0, bad.stdout)
            self.assertIn('guard fail', bad.stdout + bad.stderr)
            (home / 'bad-guard').unlink()
            # --ping-target: the peer must answer pb ping after each switch
            with_ping = command + ['--ping-target', 'peer']
            pinged = subprocess.run(with_ping, env=env, capture_output=True, text=True, timeout=60, cwd=str(HERE))
            self.assertEqual(pinged.returncode, 0, pinged.stdout + pinged.stderr)
            (home / 'bad-ping').write_text('1')
            env_fast = dict(env, PAPERBOAT_SMOKE_READY_SECONDS='6')
            no_ping = subprocess.run(with_ping, env=env_fast, capture_output=True, text=True, timeout=200, cwd=str(HERE))
            self.assertNotEqual(no_ping.returncode, 0)
            self.assertIn('pb ping peer', no_ping.stdout + no_ping.stderr)

    def test_team_checks_run_on_the_teammate_as_member_and_on_profiled_devices_as_owner(self):
        # team-lifecycle/team-roles need a signed-in teammate profile (teammate_profile.py): the --teammate device
        # (default teammate) runs them as the member, every other device as the owner, a container only when its
        # profile is signed in (here boxb has one, boxa does not).
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        body = (prefix + r"""
stage_terminal_fixtures() { return 0; }
on() {
  device=$1; shift
  case "$*" in *device-smoke/teammate/config*) [ "$device" = boxb ]; return ;; esac
  printf '%s %s\n' "$device" "$*" >> "$CALLS"
  group=team-lifecycle; case "$*" in *--roles*) group=team-roles ;; esac
  printf '{"check":"%s","status":"PASS","create_get_list_delete":true,"invite_accept_decline_cancel":true,"independent_verified_recipient":true,"roles_remove_leave_transfer":true,"enrollment_preserved":true}' "$group"
}
TLIST=($TEAM_TARGETS)
test_team_checks
""")
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            self.write_script(script, body)
            cases = (('boxa boxb', [], {'boxb', 'teammate'}, 'teammate'), ('linux', [], {'linux', 'teammate'}, 'teammate'),
                     ('teammate', [], {'teammate'}, 'teammate'),
                     ('boxa boxb', ['--teammate', 'boxc'], {'boxb', 'boxc'}, 'boxc'))
            for number, (targets, extra, expected_devices, teammate) in enumerate(cases):
                calls = pathlib.Path(directory) / ('calls-%d' % number)
                result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux', *extra],
                                        env=dict(os.environ, CALLS=str(calls), TEAM_TARGETS=targets,
                                                 SMOKE_CT_MAP='boxa=h:c1,boxb=h:c2,boxc=h:c3'),
                                        capture_output=True, text=True, timeout=30)
                self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                lines = calls.read_text().splitlines()
                devices = {line.split()[0] for line in lines if 'team_lifecycle.py' in line}
                self.assertEqual(devices, expected_devices, (targets, lines))
                for line in lines:
                    if 'team_lifecycle.py' in line:
                        self.assertEqual('--device-role member' in line, line.split()[0] == teammate, line)
                for group in ('team-lifecycle', 'team-roles'):
                    for device in expected_devices:
                        self.assertRegex(result.stdout, group + ':' + device + r'\s+PASS')

    def run_new_check(self, function, env, payload, devices='boxa boxb'):
        """Run one smoke function (test_env_scopes / test_update_scheduled) with a fake `on` that logs its commands."""
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        body = prefix + r"""
stage_terminal_fixtures() { return 0; }
on() {
  device=$1; shift
  printf '%s %s\n' "$device" "$*" >> "$CALLS"
  case "$*" in *python3*) printf '%s' "$PAYLOAD" ;; esac
}
TLIST=($DEVICES)
""" + function + "\n"
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            self.write_script(script, body)
            calls = pathlib.Path(directory) / 'calls'
            result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                    env=dict(os.environ, CALLS=str(calls), PAYLOAD=payload, DEVICES=devices, **env),
                                    capture_output=True, text=True, timeout=30)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            return result.stdout, calls.read_text() if calls.exists() else ''

    def test_env_scopes_runs_with_a_vault_file_against_the_other_device_and_needs_every_assertion(self):
        good = json.dumps({'check': 'env-scopes', 'status': 'PASS', 'personal_in_exec_and_terminal': True,
                           'override_isolated_to_machine': True, 'unset_restores_and_removes': True,
                           'never_in_output_or_diagnostics': True})
        with tempfile.TemporaryDirectory() as directory:
            vault = pathlib.Path(directory) / 'vault.pw'
            vault.write_text('x')
            out, calls = self.run_new_check('test_env_scopes', {'SMOKE_ENV_VAULT_FILE': str(vault)}, good)
            self.assertRegex(out, r'env-scopes:boxa\s+PASS')
            self.assertRegex(out, r'env-scopes:boxb\s+PASS')
            self.assertIn('env_scopes.py boxb --password-file', calls)
            self.assertIn('env_scopes.py boxa --password-file', calls)
            partial = json.dumps(dict(json.loads(good), never_in_output_or_diagnostics=False))
            out, _ = self.run_new_check('test_env_scopes', {'SMOKE_ENV_VAULT_FILE': str(vault)}, partial)
            self.assertRegex(out, r'env-scopes:boxa\s+FAIL')
            out, _ = self.run_new_check('test_env_scopes', {'SMOKE_ENV_VAULT_FILE': str(vault)}, good, devices='boxa')
            self.assertRegex(out, r'env-scopes:boxa\s+FAIL.*second machine')
            out, calls = self.run_new_check('test_env_scopes', {}, good)
            self.assertNotIn('env-scopes', out)
            self.assertEqual(calls, '')

    def test_update_window_runs_only_for_a_named_scenario_and_needs_the_right_outcome(self):
        releases = {'SMOKE_RELEASE_OLD': '2026.11.27.0', 'SMOKE_RELEASE_NEW': '2026.11.27.3'}
        hold = json.dumps({'check': 'update-window-hold', 'status': 'PASS', 'installed': '2026.11.27.0', 'latest': '2026.11.27.3',
                           'window': '09:14', 'stayed_on': '2026.11.27.0', 'samples': [{'version': '2026.11.27.0'}]})
        out, calls = self.run_new_check('test_update_window', dict(releases, SMOKE_UPDATE_WINDOW='hold'), hold, devices='boxa')
        self.assertRegex(out, r'update-window-hold:boxa\s+PASS')
        self.assertIn('update_window_hold.py --scenario hold --installed 2026.11.27.0 --latest 2026.11.27.3', calls)
        moved = json.dumps(dict(json.loads(hold), stayed_on='2026.11.27.3'))
        out, _ = self.run_new_check('test_update_window', dict(releases, SMOKE_UPDATE_WINDOW='hold'), moved, devices='boxa')
        self.assertRegex(out, r'update-window-hold:boxa\s+FAIL')
        missed = json.dumps({'check': 'update-window-missed', 'status': 'PASS', 'installed': '2026.11.27.0', 'latest': '2026.11.27.3',
                             'window': '09:03', 'seconds_to_catch_up': 240, 'samples': [{'version': '2026.11.27.3'}]})
        out, _ = self.run_new_check('test_update_window', dict(releases, SMOKE_UPDATE_WINDOW='missed'), missed, devices='boxa')
        self.assertRegex(out, r'update-window-missed:boxa\s+PASS')
        stuck = json.dumps(dict(json.loads(missed), samples=[{'version': '2026.11.27.0'}]))
        out, _ = self.run_new_check('test_update_window', dict(releases, SMOKE_UPDATE_WINDOW='missed'), stuck, devices='boxa')
        self.assertRegex(out, r'update-window-missed:boxa\s+FAIL')
        out, none = self.run_new_check('test_update_window', releases, hold, devices='boxa')
        self.assertRegex(out, r'update-window\s+NOT RUN')
        self.assertNotIn('update_window_hold.py', none)

    def test_scheduled_update_compares_a_device_offset_stamp_in_utc(self):
        import update_scheduled
        self.assertEqual(update_scheduled.utc_stamp('2026-11-11T04:00:00+05:30'), '2026-11-10T22:30')
        self.assertEqual(update_scheduled.utc_stamp('2026-11-10T22:30:00Z'), '2026-11-10T22:30')

    def test_update_scheduled_runs_only_when_asked_and_reports_where_the_machine_went(self):
        good = json.dumps({'check': 'update-scheduled', 'status': 'PASS', 'transfers_both_ways': True,
                           'from': '2026.10.25.1', 'to': '2026.10.26.0',
                           'disabled_stayed_put': True, 'settings_restored': True})
        asked = {'SMOKE_SCHEDULED_UPDATE': '1', 'SMOKE_UPDATE_PEER': 'boxb'}
        out, calls = self.run_new_check('test_update_scheduled', asked, good)
        self.assertRegex(out, r'update-scheduled:boxa\s+PASS')
        self.assertIn('2026.10.26.0', out)
        self.assertIn('update_scheduled.py', calls)
        stayed = json.dumps(dict(json.loads(good), disabled_stayed_put=False))
        out, _ = self.run_new_check('test_update_scheduled', asked, stayed)
        self.assertRegex(out, r'update-scheduled:boxa\s+FAIL')
        out, alone = self.run_new_check('test_update_scheduled', {'SMOKE_SCHEDULED_UPDATE': '1'}, good)  # no second machine
        self.assertRegex(out, r'update-scheduled\s+NOT RUN')
        self.assertNotIn('update_scheduled.py', alone)
        out, calls = self.run_new_check('test_update_scheduled', {}, good)  # not asked: its own NOT RUN line, nothing runs, never PASS
        self.assertRegex(out, r'update-scheduled\s+NOT RUN\s+0s\s+no older official release of the current code')
        self.assertNotIn('update_scheduled.py', calls)
        out, _ = self.run_new_check('test_update_scheduled', {'SMOKE_RELEASE_OLD': '2026.11.25.0', 'SMOKE_RELEASE_NEW': '2026.11.25.1'}, good)
        self.assertRegex(out, r'update-scheduled\s+NOT RUN.*not a paired official install on SMOKE_RELEASE_OLD')  # R1 and R2 given: the fixture is what is missing

    def test_operator_login_completes_the_second_factor_with_the_authenticator_key(self):
        import update_floor
        # RFC 6238 appendix B, SHA-1: T=59 is 287082 (six digits of 94287082).
        self.assertEqual(update_floor.totp('GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ', now=59), '287082')
        calls = []

        def runner(command, input=None, **kwargs):
            body = json.loads(input) if input else {}
            calls.append((command[-1].split(' -X ')[1].split(' ')[0] + ' ' + command[-1].split(' https')[0].split(' ')[-1], body))
            path = command[-1]
            if '/v1/operator/login' in path:
                out = '{"data":{"csrf_token":"c","mfa":"verify"}}\nHTTP 200'
            elif '/v1/operator/mfa/verify' in path:
                out = '{"data":{"mfa":"verified"}}\nHTTP 200'
            else:
                out = '{}\nHTTP 404'
            return subprocess.CompletedProcess(command, 0, stdout=out, stderr='')
        with tempfile.TemporaryDirectory() as directory:
            cred = pathlib.Path(directory) / "cred"
            cred.write_text('op@example.test\nsecret pass\nGEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ\n')
            operator = update_floor.Operator('host', cred, runner=runner)
            operator.login()
            self.assertEqual(operator.csrf, 'c')
            self.assertEqual(len(calls), 2)
            self.assertEqual(len(calls[1][1]['code']), 6)
            cred.write_text('op@example.test\nsecret pass\n')
            with self.assertRaises(RuntimeError) as refused:
                update_floor.Operator('host', cred, runner=runner).login()
            self.assertIn('second factor', str(refused.exception))

    def test_update_floor_runs_against_staging_only_when_configured_and_needs_every_assertion(self):
        good = {'check': 'update-floor', 'status': 'PASS', 'refused': ['machine list', 'session list', 'exec'],
                'custom_unaffected': True, 'floor_cleared': True}
        env = {'SMOKE_STAGING_FLOOR_CRED': '/cred', 'SMOKE_STAGING_OFFICIAL': 'off', 'SMOKE_STAGING_CUSTOM': 'dev'}
        with tempfile.TemporaryDirectory() as directory:
            fake = pathlib.Path(directory) / 'floor.sh'
            fake.write_text('#!/bin/sh\necho "$@" >> "$CALLS_LOG"\nprintf \'%s\' "$FLOOR_RESULT"\n')
            fake.chmod(0o755)
            log = pathlib.Path(directory) / 'log'
            run = lambda payload, extra=None: self.run_new_check(
                'test_update_floor', dict(env, SMOKE_UPDATE_FLOOR_CMD=str(fake), CALLS_LOG=str(log), FLOOR_RESULT=json.dumps(payload), **(extra or {})), '')[0]
            self.assertRegex(run(good), r'update-floor\s+PASS')
            self.assertIn('--official off --custom dev', log.read_text())
            self.assertRegex(run(dict(good, floor_cleared=False)), r'update-floor\s+FAIL')
            self.assertRegex(run(dict(good, refused=['machine list'])), r'update-floor\s+FAIL')
            self.assertIn('--floor 2026.10.26.0', (run(good, {'SMOKE_STAGING_FLOOR': '2026.10.26.0'}) and log.read_text()))
            out, _ = self.run_new_check('test_update_floor', {}, '')  # no staging fixture: NOT RUN with the reason, never PASS
            self.assertRegex(out, r'update-floor\s+NOT RUN\s+0s\s+no older official release of the current code')
            self.assertIn('--floor 2026.11.25.1', (run(good, {'SMOKE_RELEASE_NEW': '2026.11.25.1'}) and log.read_text()))  # the floor defaults to R2

    def test_private_https_reads_the_domain_where_local_access_show_reports_it(self):
        # `pb config local-access show --json` carries the domain at the top level, beside local_access
        # (the machine guard owns it); the check used to read local_access.domain and died on a KeyError.
        import private_access
        with tempfile.TemporaryDirectory() as directory:
            fake = pathlib.Path(directory) / 'pb'
            fake.write_text('#!/bin/sh\necho \'{"ok":true,"data":{"path":"/c.json","domain":"example.test",'
                            '"local_access":{"service_aliases":[]}}}\'\n')
            fake.chmod(0o700)
            self.assertEqual(private_access.local_access_domain(fake), 'example.test')

    def test_a_windows_source_runs_its_python_checks_on_the_controller_not_in_powershell(self):
        # `on windows` is PowerShell, which has no python3: check scripts reach a Windows device through device_py/ctl.
        text = (HERE / 'smoke.sh').read_text()
        for script in ('terminal_lifecycle.py', 'session_lifecycle.py', '$script $target$extra'):
            self.assertIn('device_py "$source" ' + ('"$script" $target$extra' if script.startswith('$') else script), text)
        self.assertNotIn('on "$source" "python3', text)
        self.assertNotRegex(text, r'\bon "\$(source|device)" "python3')

    def test_transfer_resume_interrupts_only_a_batch_seen_in_flight(self):
        import transfer_resume

        class Job:
            def __init__(self, events, ends_at=None):
                self.events, self.reads, self.ends_at = events, 0, ends_at

            def stderr(self):
                self.reads += 1
                return ('\n'.join(json.dumps(e) for e in self.events[:self.reads]) + '\nnot json\n').encode()

            def poll(self):
                return 0 if self.ends_at and self.reads >= self.ends_at else None
        progress = {'event': 'transfer_progress', 'total_bytes': 10}
        moving = [dict(progress, bytes_sent=0), dict(progress, bytes_sent=3)]
        quiet = dict(now=lambda: 0, sleep=lambda seconds: None)
        self.assertEqual(transfer_resume.in_flight(Job(moving), 'ended', **quiet)['bytes_sent'], 3)
        # A path faster than the fixture: the send ends (or only reports everything sent) before an interruption.
        for job in (Job(moving[:1], ends_at=2), Job([dict(progress, bytes_sent=10)], ends_at=3)):
            with self.assertRaisesRegex(RuntimeError, '^ended$'):
                transfer_resume.in_flight(job, 'ended', **quiet)
        clock = iter([0, 200])
        with self.assertRaisesRegex(RuntimeError, 'no progress within'):
            transfer_resume.in_flight(Job([]), 'ended', now=lambda: next(clock), sleep=lambda seconds: None)

    def test_transfer_resume_sizes_the_batch_from_the_pilot_rate(self):
        import transfer_resume as t
        mib = 1 << 20
        self.assertEqual(t.file_size_for(20 * mib), 300 * mib)  # 60 s of a 20 MiB/s path over 4 files, whole MiB
        self.assertEqual(t.file_size_for(1 * mib), t.MIN_FILE_SIZE)  # a slow path still moves a real batch
        self.assertEqual(t.file_size_for(1000 * mib), t.MAX_FILE_SIZE)  # never past the Automatic 2 GB bound
        self.assertLess(t.FILES * t.MAX_FILE_SIZE, 2 * 10 ** 9)

    def test_version_rows_match_the_whole_version_and_the_update_survives_a_dead_terminal(self):
        text = (HERE / 'smoke.sh').read_text()
        line = next(l for l in text.splitlines() if l.startswith('has_version()'))

        def has(version, output):
            return subprocess.run(['bash', '-c', line + '\nhas_version "$1" <<<"$2"', 'x', version, output]).returncode == 0
        self.assertTrue(has('1.2.3', 'Version 1.2.3'))
        self.assertFalse(has('1.2', 'Version 1.2.3'))  # a prefix is not the version
        self.assertFalse(has('dev-0de96a1e1', 'pb dev-0de96a1e1f'))
        self.assertTrue(has('dev-0de96a1e1', 'pb dev-0de96a1e1 (commit x)'))
        body = text[text.index('update_target() {'):text.index('# Each source gets one compressed fixture upload')]
        self.assertNotIn('    return\n  fi\n  start_long_ssh', body)  # a dead terminal no longer ends the update early
        self.assertIn('terminal_ready=0', body)

    def test_every_remote_command_is_traced_without_changing_its_result(self):
        text = (HERE / 'smoke.sh').read_text()
        body = text[text.index('on() {\n  local at'):text.index('on_device() {\n')]
        with tempfile.TemporaryDirectory() as results:
            done = subprocess.run(['bash', '-c', 'set -uo pipefail\nRESULTS_DIR=$1 RUN_ID=r SMOKE_MACOS_PASSWORD=pw-fixture\n' + body +
                                   'on_device() { cat; echo " out"; return 7; }\nout=$(printf in | on dev "run pw-fixture now"); echo "$out/$?"', 'x', results],
                                  capture_output=True, text=True)
            self.assertEqual(done.stdout, 'in out/7\n')  # stdin, output and exit code pass through
            trace = Path(results, 'diagnostics', 'r.commands')
            self.assertRegex(trace.read_text(), r'^\S+ \d+s rc=7 dev: run \*\*\* now\n$')
            self.assertEqual(trace.stat().st_mode & 0o77, 0)

    def test_every_application_pair_check_reports_what_the_pair_row_requires(self):
        text = (HERE / 'smoke.sh').read_text()
        for line in text.splitlines():
            if line.startswith('test_application_pairs ') and not line.startswith('test_application_pairs()'):
                script = (HERE / line.split()[2]).read_text()
                self.assertIn('enrollment_unchanged', script, line)

    def test_exec_ssh_after_restart_needs_a_remote_answer_inside_the_deadline(self):
        import exec_ssh_after_restart as e
        self.assertEqual(e.verdict(1.0, 0, '12345\r\n', '12345'), (True, ''))
        self.assertFalse(e.verdict(5.1, 0, '12345\n', '12345')[0])  # too late
        self.assertFalse(e.verdict(1.0, 255, '12345\n', '12345')[0])  # failed
        self.assertFalse(e.verdict(1.0, 0, 'echo $((1+2))=12345\n', '12345')[0])  # the number only inside quoted text
        for windows in (False, True):
            with patch.object(e.windows_target, 'is_windows', lambda *a: windows):
                argv, expected = e.probe(None, 'peer')
                self.assertNotIn(expected, ' '.join(argv))  # the answer is computed remotely, not typed
        with patch.object(e.windows_target, 'is_windows', lambda *a: False):
            argv, expected = e.probe(None, 'peer', 'ssh')
            self.assertEqual(len(argv), 1)  # pb ssh joins its arguments for the remote shell: one command string
            self.assertTrue(argv[0].startswith('echo $(('))
        clock = iter([6])
        with self.assertRaisesRegex(RuntimeError, 'still failing 5s after the restart'):
            e.attempt(None, 'exec', 'peer', argv, expected, 0, now=lambda: next(clock))

    def test_a_failed_exec_ssh_leg_keeps_the_sshd_and_daemon_log_before_the_next_restart(self):
        import exec_ssh_after_restart as e
        seen = []

        def run(argv, **options):
            seen.append(argv[-1])
            return SimpleNamespace(stdout='log of ' + str(len(seen)), stderr='')
        with patch.object(e, 'restart_local', lambda binary: None), \
                patch.object(e, 'attempt', lambda *a: (_ for _ in ()).throw(RuntimeError('ssh self: still failing'))), \
                patch.object(e.subprocess, 'run', run):
            with self.assertRaisesRegex(RuntimeError, 'still failing'):
                e.cold(None, 'ssh', 'self', ['x'], '1', 'ssh self')
        self.assertTrue(any('-u ssh -u sshd' in script for script in seen) and any('paperboat' in script for script in seen))
        found = [p for p in Path(tempfile.gettempdir()).glob('paperboat-f1-error-leg-*') if 'log of 1' in p.read_text()]
        self.assertEqual(len(found), 1)
        self.assertEqual(found[0].stat().st_mode & 0o777, 0o600)
        self.assertIn('leg ssh self', found[0].read_text())
        found[0].unlink()
        text = e.leg_logs('x', 5, run=lambda *a, **k: (_ for _ in ()).throw(OSError('no sh')))
        self.assertIn('not collected: no sh', Path(text).read_text())
        Path(text).unlink()

    def test_exec_ssh_after_restart_names_the_daemon_events_of_a_stalled_leg(self):
        import exec_ssh_after_restart as e
        with tempfile.NamedTemporaryFile('w', suffix='.ndjson', delete=False) as f:
            for at, category, fields in (('2026-12-03T17:55:30Z', 'peer_stream', {'component': 'ssh'}),  # before the leg
                                         ('2026-12-03T17:55:36Z', 'terminal', {'step': 'admission_ack', 'state': 'failed', 'duration_ms': '10001'}),
                                         ('2026-12-03T17:55:37Z', 'billing', {})):  # not a connection event
                f.write(json.dumps({'at': at, 'category': category, 'code': 'redial_step', 'fields': fields}) + '\nnot json\n')
        lines = e.daemon_events_since(1796320535, [f.name])  # 2026-12-03T17:55:35Z
        os.unlink(f.name)
        self.assertEqual(lines, ['2026-12-03T17:55:36Z terminal/redial_step step=admission_ack state=failed duration_ms=10001'])
        err = subprocess.TimeoutExpired(['pb'], 9, stderr=b'pb: waiting for the stream\n')
        with patch.object(e.winhost, 'run_pb', side_effect=err):
            with self.assertRaisesRegex(RuntimeError, 'no answer within .*waiting for the stream'):
                e.attempt(None, 'ssh', 'self', ['x'], '1', 0, now=iter([0, 0, 11]).__next__)

    def test_a_failed_windows_leg_keeps_every_attempt_and_its_daemon_events(self):
        # G-47 windows (full2): exec peer took 5.3 s and kept only "no answer"; the attempts and events behind it were lost.
        import exec_ssh_after_restart as e
        results = [{'leg': 'exec self', 'ok': True, 'seconds': 3.0, 'limit': 5.0, 'why': 'no attempt', 'restart_s': 4.21,
                    'attempts': [{'at': 0.0, 's': 2.95, 'rc': 0, 'ok': True, 'err': ''}], 'events': []},
                   {'leg': 'exec peer', 'ok': False, 'seconds': 5.3, 'limit': 5.0, 'restart_s': 4.4,
                    'why': 'exit -1: no answer, killed after 1630 ms; stderr before the kill: ',
                    'attempts': [{'at': 0.0, 's': 3.12, 'rc': 1, 'ok': False, 'err': 'pb: the service is not ready yet'},
                                 {'at': 3.37, 's': 1.93, 'rc': -1, 'ok': False, 'err': 'no answer, killed after 1630 ms; stderr before the kill: '}],
                    'events': ['2026-12-08T17:37:25Z peer_connect/redial_step step=carrier_dial state=ready duration_ms=2900']}]
        out = io.StringIO()
        with redirect_stdout(out), self.assertRaises(RuntimeError) as caught:
            e.legs_verdict(results)
        message = str(caught.exception)
        self.assertNotIn('exec self', message)  # only the failed leg is the verdict
        for text in ('attempt at +0.00s took 3.12s: exit 1: pb: the service is not ready yet', 'attempt at +3.37s took 1.93s: exit -1',
                     'step=carrier_dial state=ready duration_ms=2900', 'pb service restart took 4.40s'):
            self.assertIn(text, message)
        self.assertIn('attempt at +0.00s took 2.95s: exit 0', out.getvalue())  # a passing leg's timing is printed too
        self.assertIn('PASS exec self 3.0s', out.getvalue())
        self.assertIn('Events $since', e.DEVICE_LEGS)  # every leg reads its daemon events
        self.assertIn('stderr before the kill', e.DEVICE_LEGS)

    def test_ssh_port_change_puts_the_port_back_and_waits_for_a_remote_answer(self):
        import ssh_port_change as p
        calls = []

        def fake_set(binary, target, port):
            calls.append(port)
        restarts = []
        with patch.object(p, 'set_port', fake_set), patch.object(p, 'works', lambda *a: None), \
                patch.object(p, 'restart_worker', lambda *a: restarts.append(list(calls))), \
                patch.object(p.winhost, 'pb_path', lambda: 'pb'), patch.object(p, 'registration', dict), patch.object(p.sys, 'argv', ['x', 'peer']):
            p.main()
        self.assertEqual(calls, [p.UNUSED_PORT, 22, 22])  # away, back, and the exit-path restore
        self.assertEqual(restarts, [[p.UNUSED_PORT]])  # the new worker starts while the unusable port is saved
        calls.clear()
        outcomes = iter([None, RuntimeError('still failing')])

        def second_fails(*a):
            outcome = next(outcomes)
            if outcome:
                raise outcome
        with patch.object(p, 'set_port', fake_set), patch.object(p, 'works', second_fails), \
                patch.object(p, 'restart_worker', lambda *a: None), \
                patch.object(p.winhost, 'pb_path', lambda: 'pb'), patch.object(p, 'registration', dict), patch.object(p.sys, 'argv', ['x', 'peer']):
            with self.assertRaisesRegex(RuntimeError, 'did not work again within 30s of the port going back to 22 on a worker started while 2201 was saved'):
                p.main()
        self.assertEqual(calls[-1], 22)  # restored although the check failed

    def test_exec_ssh_after_restart_on_windows_times_each_leg_inside_the_device(self):
        import exec_ssh_after_restart as e
        sent = {}

        class FakeDevice:
            def ps(self, step, script, timeout, **payload):
                sent.update(payload, script=script)
                return 0, json.dumps(FakeDevice.results)

        class FakePb:  # what winhost.WindowsPb offers: the device and the pb path on it
            device, exe = FakeDevice(), 'C:\\pb.exe'
        leg = {'leg': 'exec self', 'ok': True, 'seconds': 2.4, 'limit': 5, 'why': ''}
        FakeDevice.results = [leg, dict(leg, leg='ssh self', seconds=3.6, limit=10), dict(leg, leg='exec peer'), dict(leg, leg='ssh peer', limit=10)]
        is_windows = patch.object(e.windows_target, 'is_windows', lambda binary, target: target == 'me')
        with is_windows:
            e.windows_legs(FakePb, 'me', 'peer')
        self.assertEqual([l['label'] for l in sent['legs']], ['exec self', 'exec peer', 'ssh self', 'ssh peer'])
        self.assertEqual(sent['pb'], 'C:\\pb.exe')
        self.assertEqual([l['deadline'] for l in sent['legs']], [5.0, 5.0, 10.0, 10.0])  # exec 5 s, ssh 10 s (measured cold p50/max Mac 6.6/7.2 s), timed in the device script
        script = sent['script']
        self.assertLess(script.index('foreach'), script.index("'service','restart'"))  # a restart inside the loop: every leg is cold, in the device script
        FakeDevice.results[2] = dict(leg, leg='ssh self', ok=False, seconds=10.0, limit=10, why='exit -1')
        with is_windows, self.assertRaisesRegex(RuntimeError, 'ssh self: exit -1 after 10.0s, over its 10s limit'):
            e.windows_legs(FakePb, 'me', 'peer')
        with is_windows, patch.object(e, 'registration', dict), patch.object(e, 'windows_legs') as windows, patch.object(e, 'restart_local'), patch.object(e, 'run_all'), \
                patch.object(e.winhost, 'pb_path', lambda: 'pb'), patch.object(sys, 'argv', ['x', 'peer', '--self', 'me']):
            e.main()  # a Unix or Mac client keeps the old flow
        windows.assert_not_called()
        calls = []
        with is_windows, patch.object(e, 'registration', dict), patch.object(e, 'restart_local', lambda b: calls.append('restart')), \
                patch.object(e, 'attempt', lambda b, c, t, a, x, started: calls.append(c + ' ' + t)), \
                patch.object(e, 'run_all', lambda *steps: [f() for _, f in steps]), patch.object(e.winhost, 'pb_path', lambda: 'pb'), \
                patch.object(sys, 'argv', ['x', 'peer', '--self', 'me']):
            e.main()
        self.assertEqual(calls, ['restart', 'exec me', 'restart', 'exec peer', 'restart', 'ssh me', 'restart', 'ssh peer'])  # one cold restart per leg

    def test_not_run_rows_are_their_own_status_and_never_fail_the_run(self):
        text = (HERE / 'smoke.sh').read_text()
        body = text[text.index('record() {'):text.index('# Preserve the actual failure')]

        def failed_after(status):
            script = 'ROWS=(); FAILED=0\n' + body + '\nrecord x "$1" 0 why >/dev/null\necho "$FAILED"'
            return subprocess.run(['bash', '-c', script, 'x', status], capture_output=True, text=True).stdout.strip()
        self.assertEqual(failed_after('NOT RUN'), '0')  # reported in its own summary line, exit code unchanged
        self.assertEqual(failed_after('FAIL'), '1')
        self.assertIn("grep -c '|NOT RUN|'", text)  # counted apart from PASS and FAIL
        self.assertIn('(PASS|FAIL|SKIP|NOT RUN)', (HERE / 'final_recheck.py').read_text())  # the final run reads the new status too

    def test_release_hop_rows_run_with_two_releases_and_say_what_is_missing_without(self):
        text = (HERE / 'smoke.sh').read_text()
        body = text[text.index('release_gap() {'):text.index('# F14-06')]

        def gap(**env):
            script = body + '\nrelease_gap "fixture missing"'
            return subprocess.run(['bash', '-c', script], capture_output=True, text=True, env={'PATH': os.environ['PATH'], **env}).stdout.strip()
        self.assertEqual(gap(), 'no older official release of the current code (SMOKE_RELEASE_OLD and SMOKE_RELEASE_NEW are not both set)')
        self.assertIn('no older official release', gap(SMOKE_RELEASE_OLD='2026.11.25.0'))  # R2 alone is no hop
        self.assertEqual(gap(SMOKE_RELEASE_OLD='2026.11.25.0', SMOKE_RELEASE_NEW='2026.11.25.1'), 'fixture missing')  # R1 and R2: the row is only missing its fixture
        for row in ('update-scheduled', 'update-floor'):
            self.assertRegex(text, r'record %s "NOT RUN" 0 "\$\(release_gap ' % row)
        self.assertIn('floor=${SMOKE_STAGING_FLOOR:-${SMOKE_RELEASE_NEW:-}}', text)  # the floor is R2, so R1 is the refused build
        recheck = (HERE / 'final_recheck.py').read_text()
        self.assertIn("'NOT RUN' if missing == 'previous' else 'FAIL'", recheck)  # no R1: the history extra is NOT RUN, a missing build file stays FAIL
        self.assertNotIn('2026.10.27.0', recheck)  # no old official release baked in

    def test_network_inventory_waits_for_relay_sync_bounded(self):
        import network_inventory
        syncing = SimpleNamespace(returncode=1, stdout=json.dumps(
            {'ok': False, 'error': {'code': 'relay_inventory_unavailable'}}), stderr='')
        ready = SimpleNamespace(returncode=0, stdout='{}', stderr='')
        clock = [0.0]

        def sleep(seconds):
            clock[0] += seconds
        answers = [syncing, syncing, ready]
        with patch.object(network_inventory, 'command_result', side_effect=lambda *a, **k: answers.pop(0)):
            network_inventory.wait_for_relay_sync('pb', seconds=60, sleep=sleep, now=lambda: clock[0])
        self.assertEqual((answers, clock[0]), ([], 6))  # backoff 2s then 4s
        # Any other failure goes straight to the asserted reading, which reports it.
        other = SimpleNamespace(returncode=1, stdout=json.dumps({'ok': False, 'error': {'code': 'not_signed_in'}}), stderr='')
        with patch.object(network_inventory, 'command_result', return_value=other) as call:
            network_inventory.wait_for_relay_sync('pb', seconds=60, sleep=sleep, now=lambda: clock[0])
        self.assertEqual(call.call_count, 1)
        # Never ready: fails at the deadline with the last answer kept in a private diagnostic.
        with patch.object(network_inventory, 'command_result', return_value=syncing), \
                patch.object(network_inventory, 'command_diagnostic', return_value='diag'), \
                self.assertRaisesRegex(RuntimeError, 'still relay_inventory_unavailable after 60s'):
            network_inventory.wait_for_relay_sync('pb', seconds=60, sleep=sleep, now=lambda: clock[0])

    def test_reset_lifecycle_never_overlaps_the_long_session_holds(self):
        # A re-pair drops the target's in-flight sessions by design; resetting mid-hold failed ssh-long, not the product.
        text = (HERE / 'smoke.sh').read_text()
        main = text.split('# Long-running work starts first')[1]
        self.assertEqual(main.count('\ntest_reset_lifecycle\n'), 1)
        self.assertGreater(main.index('\ntest_reset_lifecycle\n'), main.index('collect "exec-long:$t"'))
        self.assertGreater(main.index('\ntest_reset_lifecycle\n'), main.index('collect "ssh-long:$t"'))
        self.assertGreater(main.index('\ntest_reset_lifecycle\n'), main.index('\ntest_forward_live\n'))

    def test_the_carrier_budget_is_asserted_on_real_devices_with_the_ci_floor_off(self):
        # The Go test floors the budget only when GITHUB_ACTIONS=true; this check runs it on each device without that.
        text = (HERE / 'smoke.sh').read_text()
        self.assertIn('test_carrier_throughput\n', text)
        body = text.split('test_carrier_throughput() {')[1].split('\ntest_reset_lifecycle() {')[0]
        self.assertIn('TestQUICCarrierStreamHoldsTheBudgetAtRealRTT', body)
        self.assertNotIn('GITHUB_ACTIONS', body)
        self.assertIn('--- PASS: TestQUICCarrierStreamHoldsTheBudgetAtRealRTT', body)
        # PowerShell splits a bare -test.run at the dot: the Windows line passes quoted -test.flag=value words.
        windows = [line for line in body.splitlines() if 'on "$WINDOWS_TARGET"' in line][0]
        self.assertIn("'-test.run=^TestQUICCarrierStreamHoldsTheBudgetAtRealRTT", windows)
        self.assertNotRegex(windows, r" -test\.")

    def test_the_terminal_receipt_accepts_the_windows_phase_set_for_a_windows_target(self):
        text = (HERE / 'smoke.sh').read_text()
        body = text.split('--check all --monitor-path')[1].split('record "$id" PASS')[0]
        self.assertIn('if sys.argv[3]==sys.argv[4]: phases="input_output unicode resize colour ctrl_c exit exact_session_cleanup"', body)
        self.assertIn('"$out" "$target" "$target" "$WINDOWS_TARGET"', body)

    def test_a_container_stands_in_for_a_device_name(self):
        # SMOKE_CT_MAP sends a device's commands through ssh to `docker exec` in its container; devices
        # that are not mapped keep their own transport.
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            ssh = root / 'ssh'
            ssh.write_text('#!/bin/sh\nfor a in "$@"; do last=$a; done\nprintf \'%s\\n\' "$last" > "$SSH_LAST"\n')
            ssh.chmod(0o700)
            script = root / 'smoke.sh'
            self.write_script(script, prefix + '\non box-a "echo \'hi there\'"\nct_of box-b || echo unmapped\n')
            shutil.copy(HERE / 'ct_env.sh', root / 'ct_env.sh')
            last = root / 'last'
            result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                    env=dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'], SSH_LAST=str(last),
                                             SMOKE_CT_MAP='box-a=dockerhost:ct-a,box-c=dockerhost:ct-c'),
                                    capture_output=True, text=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            command = last.read_text()
            self.assertIn('sudo -n docker exec -i -u pbt -e HOME=/home/pbt -e XDG_RUNTIME_DIR=/run/user/1000', command)
            self.assertIn(' ct-a bash -lc ', command)
            self.assertIn('hi\\ there', command)
            self.assertIn('unmapped', result.stdout)
            # The container host's docker command and the container's user are configurable (linux: plain docker, user tester).
            result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                    env=dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'], SSH_LAST=str(last),
                                             SMOKE_CT_MAP='box-a=dockerhost:ct-a', SMOKE_CT_USER='tester', SMOKE_CT_UID='1001',
                                             SMOKE_CT_DOCKER='docker'),
                                    capture_output=True, text=True, timeout=15)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            command = last.read_text()
            self.assertIn('docker exec -i -u tester -e HOME=/home/tester -e XDG_RUNTIME_DIR=/run/user/1001 ct-a', command)
            self.assertNotIn('sudo', command)

    def run_exec(self, exit_code, forged_receipt=False, transport_failure=False):
        # Exercise the smoke owner through a local shell transport; the command
        # really runs and returns the requested status, including a forged stdout receipt.
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            command = pathlib.Path(directory) / 'fake-pb'
            command.write_text('#!/usr/bin/env bash\necho "${@: -1}"\n[ "$FORGED" = 0 ] || echo rc=0\nexit "$COMMAND_EXIT"\n')
            command.chmod(0o700)
            self.write_script(script, prefix + f'\nPB_LINUX={command}\n' + '''
on() { shift; eval "$*"; [ "$TRANSPORT_FAIL" = 0 ]; }
test_exec linux
exit "$FAILED"
''')
            env = dict(os.environ, COMMAND_EXIT=str(exit_code),
                       FORGED=str(int(forged_receipt)), TRANSPORT_FAIL=str(int(transport_failure)))
            # No wall-clock bound here: the script itself bounds the only command that can wait (`timeout 120`
            # around pb exec in test_exec) and nothing reads stdin. A 10 s bound on ~0.15 s of work failed under
            # build host's load 78 (CPU starvation, not a product delay).
            return subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                  env=env, capture_output=True, text=True, stdin=subprocess.DEVNULL)

    def test_success_requires_command_and_transport_success(self):
        for code, forged, transport, expected in [(0, False, False, 0),
                                                  (7, True, False, 1),
                                                  (124, True, False, 1),
                                                  (0, False, True, 1)]:
            with self.subTest(code=code, forged=forged, transport=transport):
                result = self.run_exec(code, forged, transport)
                self.assertEqual(result.returncode, expected, result.stdout + result.stderr)
                self.assertIn('PASS' if expected == 0 else 'FAIL', result.stdout)

    def test_long_work_requires_elapsed_time_and_final_exit_receipt(self):
        prefix = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        for duration, exit_code, transport, expected in [(50, 0, 0, 0), (1, 0, 0, 1),
                                                        (50, 7, 0, 1), (50, 0, 1, 1)]:
            with self.subTest(duration=duration, exit_code=exit_code, transport=transport):
                with tempfile.TemporaryDirectory() as directory:
                    root = pathlib.Path(directory)
                    (root / 'job.start').write_text('100')
                    (root / 'job.end').write_text(str(100 + duration))
                    (root / 'job.out').write_text(f'FINAL\nrc=0\nrc={exit_code}\n')
                    script = root / 'smoke.sh'
                    self.write_script(script, prefix + r'''
RUN_ID=owned
on() { shift; local command="${*//\/tmp\/owned/$JOB_DIR}"; eval "$command"; [ "$TRANSPORT_FAIL" = 0 ]; }
collect long job FINAL 50
exit "$FAILED"
''')
                    # A failed transport would keep the readiness poll waiting;
                    # fail only the output retrieval to test that boundary.
                    script.write_text(script.read_text().replace('[ "$TRANSPORT_FAIL" = 0 ];',
                                      '[[ "$command" == test* ]] || [ "$TRANSPORT_FAIL" = 0 ];'))
                    result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                            env=dict(os.environ, JOB_DIR=directory, TRANSPORT_FAIL=str(transport)),
                                            capture_output=True, text=True, timeout=10)
                    self.assertEqual(result.returncode, expected, result.stdout + result.stderr)



class ScheduledUpdateCheck(unittest.TestCase):
    """update_scheduled.py against a simulated official machine and a fake clock (no minute is waited)."""

    class World:
        def __init__(self, updates_when_disabled=False, never_updates=False, stalls_inbound=False):
            import datetime
            self.datetime = datetime
            self.time = datetime.datetime(2026, 10, 26, 8, 55, 30, tzinfo=datetime.timezone.utc)
            self.version, self.latest = '2026.10.25.1', '2026.10.26.0'
            self.enabled, self.local_time = True, '04:00'
            self.updates_when_disabled, self.never_updates = updates_when_disabled, never_updates
            self.runtime = self.version
            self.invoked = []
            self.stalls_inbound, self.activated_at, self.sends = stalls_inbound, None, []

        def now(self):
            return self.time

        def next_run(self):
            hour, minute = map(int, self.local_time.split(':'))
            run = self.time.replace(hour=hour, minute=minute, second=0, microsecond=0)
            return run if run > self.time else run + self.datetime.timedelta(days=1)

        def sleep(self, seconds):
            before = self.time
            self.time += self.datetime.timedelta(seconds=seconds)
            hour, minute = map(int, self.local_time.split(':'))
            fired = self.time.replace(hour=hour, minute=minute, second=0, microsecond=0)
            if (self.enabled or self.updates_when_disabled) and before < fired <= self.time and not self.never_updates:
                self.version = self.runtime = self.latest
                self.activated_at = self.time

        def pending(self):  # the stability window after the swap
            return self.activated_at is not None and self.time - self.activated_at < self.datetime.timedelta(minutes=10)

        def invoke(self, binary, *args, raw=False, **kwargs):
            self.invoked.append(args)
            if args[:1] == ('--version',):
                return json.dumps({'ok': True, 'data': {'version': self.version}})
            if args[0] in ('send', 'exec'):
                direction = 'out' if args[0] == 'send' else 'in'
                assert kwargs['timeout'] == 30, kwargs
                self.sends.append((direction, self.pending()))
                if direction == 'in' and self.stalls_inbound and self.pending():
                    import pairing_lifecycle
                    raise pairing_lifecycle.CommandFailed('0 B / 64 KiB, Operation canceled')
                return ''
            assert args[:2] == ('update', 'settings') or args[0] == 'update', args
            if args[1] == 'settings':
                for index, value in enumerate(args):
                    if value.startswith('--auto='):
                        self.enabled = value.endswith('true')
                    if value == '--time':
                        self.local_time = args[index + 1]
                return {'data': {'automatic_updates': self.enabled, 'local_time': self.local_time, 'time_zone': 'UTC',
                                 'next_maintenance_at': self.next_run().strftime('%Y-%m-%dT%H:%M:%SZ') if self.enabled else '0001-01-01T00:00:00Z'}}
            if args[1] == 'status':
                return {'data': {'settings': {'enabled': self.enabled, 'local_time': self.local_time},
                                 'next_maintenance_at': self.next_run().strftime('%Y-%m-%dT%H:%M:%SZ'),
                                 'cli_version': self.version, 'runtime_version': self.runtime,
                                 'activation_pending': self.pending(), 'update_available': self.version != self.latest}}
            if args[1] == 'check':
                return {'data': {'installed_version': self.version, 'latest_version': self.latest,
                                 'update_available': self.version != self.latest, 'verified': True}}
            if args[1] == 'download':  # fetches the release ahead only; it installs nothing
                return {'data': {'downloaded': True}}
            raise AssertionError('the check must never install an update itself: %r' % (args,))

        def doctor(self, *args, **kwargs):
            if 'exec' in args:  # the check's own cleanup on the peer
                return SimpleNamespace(returncode=0, stdout='')
            return SimpleNamespace(returncode=0, stdout=json.dumps({'ok': True, 'data': {'overall': 'healthy', 'checks': [
                {'code': 'machine_guard_version', 'status': 'pass'}]}}))

    HEALTHY = {name: 'a' * 64 for name in ('cli', 'paperboat-hostd-g.service', 'paperboat-updated.service',
                                            'paperboat-carrier-g.service', 'paperboat-machineguard.service', 'paperboatd')}

    def run_check(self, world, parts=None):
        import update_scheduled
        clock = SimpleNamespace(now=world.now, sleep=world.sleep)
        with patch.object(update_scheduled, 'clock', clock), patch.object(update_scheduled.p, 'invoke', world.invoke), \
                patch.object(update_scheduled.update_health, 'components', lambda run_shell=None: parts or self.HEALTHY), \
                patch.object(update_scheduled.p, 'command_result', world.doctor), patch.object(update_scheduled, 'READY_SECONDS', 600), \
                patch.object(sys, 'argv', ['update_scheduled.py', '--me', 'boxa', '--peer', 'boxb']):
            import io, contextlib
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                update_scheduled.main()
            return json.loads(out.getvalue().strip().splitlines()[-1])

    def test_a_component_left_on_the_old_version_fails_the_row(self):
        stale = dict(self.HEALTHY, **{'paperboat-machineguard.service': 'b' * 64})
        with self.assertRaisesRegex(AssertionError, 'not on the installed pb.*machineguard'):
            self.run_check(self.World(), parts=stale)

    def test_a_transfer_that_stalls_while_the_activation_is_pending_fails_the_row_and_restores_settings(self):
        world = self.World(stalls_inbound=True)
        with self.assertRaisesRegex(AssertionError, 'during-activation: a file send into this machine did not complete within 30 s'):
            self.run_check(world)
        self.assertEqual((world.enabled, world.local_time), (True, '04:00'))

    def test_the_machine_updates_by_itself_at_the_configured_time_and_settings_are_restored(self):
        world = self.World()
        receipt = self.run_check(world)
        self.assertTrue(receipt['status'] == 'PASS' and receipt['to'] == '2026.10.26.0' and receipt['disabled_stayed_put'], receipt)
        self.assertEqual((world.enabled, world.local_time), (True, '04:00'))
        self.assertEqual(world.sends, [('in', True), ('out', True), ('in', False), ('out', False)])
        self.assertTrue(receipt['transfers_both_ways'])
        self.assertFalse(any(args[:2] == ('update', '--from') or args[:1] == ('update',) and len(args) > 1 and args[1] == 'install'
                             for args in world.invoked), 'the check must not install an update itself')
        # It downloads the release ahead (update_scheduled.py, F14-06) so the schedule step is not racing a download.
        self.assertIn(('update', 'download'), [args[:2] for args in world.invoked])
        self.assertGreaterEqual(receipt['seconds_after_configured_time'], 0)

    def test_a_schedule_that_never_fires_fails_and_still_restores_the_settings(self):
        world = self.World(never_updates=True)
        with self.assertRaisesRegex(AssertionError, 'by itself'):
            self.run_check(world)
        self.assertEqual((world.enabled, world.local_time), (True, '04:00'))

    def test_a_disabled_schedule_that_still_updates_fails(self):
        world = self.World(updates_when_disabled=True)
        with self.assertRaisesRegex(AssertionError, 'disabled schedule still updated'):
            self.run_check(world)


class EnvScopesCheck(unittest.TestCase):
    """env_scopes.py against a simulated ENV service: it must pass on correct behaviour and fail on each breakage."""

    class World:
        def __init__(self, leak_override=False, echo_value=False, unset_keeps=False, leak_diagnostics=False):
            self.personal = self.override = None
            self.name = None
            self.leak_override, self.echo_value, self.unset_keeps, self.leak_diagnostics = leak_override, echo_value, unset_keeps, leak_diagnostics

        def value_on(self, machine):
            if machine in ('target', 'machine_target') and self.override is not None:
                return self.override
            if machine == 'machine_me' and self.leak_override and self.override is not None:
                return self.override
            return self.personal

        def run(self, *args, stdin=None, timeout=90, records_value=False):
            import env_scopes
            result = self.respond(*args, stdin=stdin)
            if not records_value:  # what the real run() does: remember what commands printed
                env_scopes.Output.seen.extend([result[1], result[2]])
            return result

        def respond(self, *args, stdin=None):
            ok = lambda payload, code=0: (code, json.dumps(payload), '')
            if args[:2] == ('machine', 'list'):
                return ok({'machines': [{'id': 'machine_target', 'alias': 'target'}, {'id': 'machine_me', 'alias': 'me'}]})
            if args[:2] == ('env', 'set'):
                self.name = args[2]
                if '--machine' in args:
                    self.override = stdin
                else:
                    self.personal = stdin
                return (0, json.dumps({'ok': True, 'data': {'echo': stdin if self.echo_value else ''}}), '')
            if args[:2] == ('env', 'list'):
                return ok({'data': {'names': [self.name] if self.personal is not None else []}})
            if args[:2] == ('env', 'host'):
                return ok({'layers': [{'source': {'machine_id': 'machine_target'}}]})
            if args[:2] == ('env', 'unset'):
                if '--yes' not in args:
                    return (1, json.dumps({'ok': False}), '')
                if not self.unset_keeps:
                    if '--machine' in args:
                        self.override = None
                    else:
                        self.personal = None
                return ok({'ok': True})
            if args[0] == 'exec':
                if args[3] == 'printenv':
                    value = self.value_on(args[1])
                    return (0, value + '\n', '') if value is not None else (1, '', '')
                if args[3] == 'sh':
                    return (0, 'diagnostics.log\n' if self.leak_diagnostics else '', '')
            raise AssertionError(args)

    def run_check(self, world):
        import env_scopes
        import io, contextlib

        def terminal(machine, name, marker):
            return world.value_on('machine_target')
        with patch.object(env_scopes, 'run', world.run), patch.object(env_scopes, 'own_machine_id', lambda: 'machine_me'), \
                patch.object(env_scopes, 'terminal_sees', terminal), patch.object(env_scopes, 'WAIT_SECONDS', 1), \
                patch.object(env_scopes.time, 'sleep', lambda seconds: None), patch.object(env_scopes.Output, 'seen', []), \
                patch.object(env_scopes.subprocess, 'run', lambda *a, **k: SimpleNamespace(stdout='', returncode=1)), \
                patch.object(sys, 'argv', ['env_scopes.py', 'target']):
            out = io.StringIO()
            with contextlib.redirect_stdout(out):
                env_scopes.main()
            return json.loads(out.getvalue().strip().splitlines()[-1])

    def test_correct_scopes_pass(self):
        receipt = self.run_check(self.World())
        self.assertTrue(all(receipt[key] for key in ('personal_in_exec_and_terminal', 'override_isolated_to_machine',
                                                      'unset_restores_and_removes', 'never_in_output_or_diagnostics')), receipt)

    def test_an_override_that_reaches_the_other_machine_fails(self):
        with self.assertRaisesRegex(RuntimeError, 'leaked to the other machine'):
            self.run_check(self.World(leak_override=True))

    def test_a_value_echoed_by_a_command_fails(self):
        with self.assertRaisesRegex(RuntimeError, 'a value leaked: personal value in command output'):
            self.run_check(self.World(echo_value=True))

    def test_an_unset_that_does_not_take_fails(self):
        with self.assertRaisesRegex(RuntimeError, 'restore the personal value'):
            self.run_check(self.World(unset_keeps=True))

    def test_a_value_in_diagnostics_fails(self):
        with self.assertRaisesRegex(RuntimeError, 'diagnostics on the target'):
            self.run_check(self.World(leak_diagnostics=True))


class UpdateFloorCheck(unittest.TestCase):
    """update_floor.py against a simulated staging server and two machines (no host is contacted)."""

    class Staging:
        def __init__(self, refuse_custom=False, ignore_floor=False, clear_fails=False, no_update_hint=False):
            self.floor = ''
            self.refuse_custom, self.ignore_floor, self.clear_fails, self.no_update_hint = refuse_custom, ignore_floor, clear_fails, no_update_hint
            self.calls = []

        def policy(self):
            return {'revision': len(self.calls), 'minimum_version': self.floor}

        def set_floor(self, version, reason):
            self.calls.append((version, reason))
            if version == '' and self.clear_fails:
                raise RuntimeError('clearing failed')
            self.floor = version

    class Machine:
        def __init__(self, staging, version, official):
            self.staging, self.version, self.official, self.name = staging, version, official, 'official' if official else 'custom'

        def pb(self, *args, timeout=90):
            blocked = self.staging.floor and ((self.official and not self.staging.ignore_floor) or self.staging.refuse_custom)
            first = args[0]
            if first == '--version':
                return 0, json.dumps({'data': {'version': self.version}}), ''
            if first == 'update' and args[1] == 'check':
                return 0, json.dumps({'data': {'latest_version': '2026.10.26.0'}}), ''
            if first == 'update' and args[1] == 'status':
                return 0, json.dumps({'data': {'required': self.staging.floor}}), ''
            if first == 'auth':
                return 0, '{}', ''
            if first == 'doctor':
                return 0, json.dumps({'data': {'overall': 'healthy'}}), ''
            if blocked:
                text = 'Update required: Paperboat %s or newer. pb: This Paperboat version is no longer supported.' % self.staging.floor
                text += '' if self.staging.no_update_hint else ' Run `pb update` to continue.'
                return 1, '', text
            return 0, '{}', ''

    def run_check(self, staging, **kwargs):
        import update_floor
        official = self.Machine(staging, '2026.10.25.1', True)
        custom = self.Machine(staging, 'dev-abcdef12', False)
        with patch.object(update_floor.time, 'sleep', lambda seconds: None), patch.object(update_floor, 'WAIT_SECONDS', 1):
            return update_floor.check(staging, official, custom, **kwargs)

    def test_the_old_official_build_is_refused_the_custom_build_is_not_and_the_floor_is_cleared(self):
        staging = self.Staging()
        receipt = self.run_check(staging)
        self.assertTrue(receipt['custom_unaffected'] and receipt['floor_cleared'] and receipt['floor'] == '2026.10.26.0', receipt)
        self.assertEqual(staging.calls[0][0], '2026.10.26.0')
        self.assertEqual(staging.calls[-1], ('', ''))
        self.assertEqual(staging.floor, '')

    def test_a_floor_that_does_not_refuse_the_official_build_fails_and_is_still_cleared(self):
        staging = self.Staging(ignore_floor=True)
        with self.assertRaisesRegex(AssertionError, 'refused under the floor'):
            self.run_check(staging)
        self.assertEqual(staging.floor, '')

    def test_a_custom_build_refused_under_the_floor_fails(self):
        staging = self.Staging(refuse_custom=True)
        with self.assertRaisesRegex(AssertionError, 'custom build was refused'):
            self.run_check(staging)
        self.assertEqual(staging.floor, '')

    def test_a_refusal_without_the_update_hint_does_not_count(self):
        staging = self.Staging(no_update_hint=True)
        with self.assertRaisesRegex(AssertionError, 'refused under the floor'):
            self.run_check(staging)

    def test_a_floor_not_above_the_official_build_is_refused_up_front(self):
        with self.assertRaisesRegex(AssertionError, 'must be above'):
            self.run_check(self.Staging(), floor='2026.10.25.1')

class TerminalDriver(unittest.TestCase):
    def test_windows_probe_passes_one_cmd_compatible_arithmetic_line(self):
        prologue = (HERE / 'smoke.sh').read_text().split('# ---------------------------------------------------------------- run')[0]
        fixture = r"""
DRIVER_UPLOADED=1
exec 3>&2
record() { :; }
cleanup_terminal() { :; }
on() {
    python3() { printf '%s\n' "$@"; }
    eval "$2" >&3
    echo TERMINAL_OK
}
test_terminal windows
"""
        with tempfile.TemporaryDirectory() as directory:
            script = pathlib.Path(directory) / 'smoke.sh'
            script.write_text(prologue + fixture)
            shutil.copy(HERE / 'ct_env.sh', pathlib.Path(directory) / 'ct_env.sh')
            result = subprocess.run(['bash', str(script), '--expect-version', 'test', '--targets', 'linux'],
                                    env=dict(os.environ, PAPERBOAT_SMOKE_SNAPSHOT='1', PAPERBOAT_SMOKE_SOURCE_DIR=directory),
                                    capture_output=True, text=True, timeout=10)
        self.assertEqual(result.returncode, 0, result.stderr)
        _, _, target, name, line, token = result.stderr.splitlines()
        self.assertEqual(target, 'windows')
        marker = name.removeprefix('smoke-')
        self.assertEqual(token, marker + '-42')
        self.assertEqual(line, f'''powershell -NoProfile -Command "Write-Output ('{marker}-'+(6*7))"''')

    def test_failure_is_nonzero_and_private_output_is_withheld(self):
        driver = (HERE / 'smoke.sh').read_text().split("TERM_DRIVER=$(cat <<'PY'\n", 1)[1].split("\nPY\n)", 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            command = pathlib.Path(directory) / 'pb'
            command.write_text('#!/bin/sh\necho PRIVATE_SENTINEL\nexit 7\n')
            command.chmod(0o700)
            result = subprocess.run(['python3', '-c', driver, str(command), 'linux', 'owned',
                                     'echo computed-$((6*7))', 'computed-42'],
                                    capture_output=True, text=True, timeout=20)
            self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
            self.assertEqual(result.stdout.strip(), 'TERMINAL_FAIL')
            self.assertNotIn('PRIVATE_SENTINEL', result.stdout + result.stderr)

    def test_computed_answer_and_forced_child_cleanup(self):
        driver = (HERE / 'smoke.sh').read_text().split("TERM_DRIVER=$(cat <<'PY'\n", 1)[1].split("\nPY\n)", 1)[0]
        with tempfile.TemporaryDirectory() as directory:
            command = pathlib.Path(directory) / 'pb'
            pid_file = pathlib.Path(directory) / 'pid'
            command.write_text('#!/bin/sh\ntrap "" TERM\necho $$ > "$PID_FILE"\nwhile read -r line; do [ "$line" = exit ] || eval "$line"; done\n')
            command.chmod(0o700)
            ready, resume = pathlib.Path(directory) / 'ready', pathlib.Path(directory) / 'resume'
            process = subprocess.Popen(['python3', '-c', driver, str(command), 'linux', 'owned',
                                        'pb_smoke=$$; echo computed-$((6*7))', 'computed-42',
                                        str(ready), str(resume),
                                        '[ "$pb_smoke" = "$$" ] && echo preserved-$((6*7))', 'preserved-42'],
                                       env=dict(os.environ, PID_FILE=str(pid_file)),
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            try:
                deadline = time.monotonic() + 15
                while not ready.exists() and process.poll() is None and time.monotonic() < deadline:
                    time.sleep(0.05)
                self.assertTrue(ready.exists(), 'held terminal never acknowledged its first command')
                self.assertIsNone(process.poll(), 'terminal ended before activation completed')
                resume.touch()
                stdout, stderr = process.communicate(timeout=15)
                result = subprocess.CompletedProcess(process.args, process.returncode, stdout, stderr)
            finally:
                if process.poll() is None:
                    process.kill()
                    process.communicate()
                    if pid_file.exists():
                        try:
                            os.kill(int(pid_file.read_text()), 9)
                        except ProcessLookupError:
                            pass
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertEqual(result.stdout.strip(), 'TERMINAL_OK')
            with self.assertRaises(ProcessLookupError):
                os.kill(int(pid_file.read_text()), 0)


class WindowsInstallReceipt(unittest.TestCase):
    def test_custom_install_directory_is_preserved(self):
        path = "D:\\Owner's tools\\pb.exe"
        self.assertEqual(windows_executable({'schema_version': '1.0', 'ok': True, 'data': {'executable': path}}), path)

    def test_missing_relative_and_malformed_paths_fail(self):
        for receipt in [{}, {'ok': False, 'data': {'executable': 'C:\\tools\\pb.exe'}},
                        {'schema_version': '2.0', 'ok': True, 'data': {'executable': 'C:\\tools\\pb.exe'}},
                        *({'schema_version': '1.0', 'ok': True, 'data': {'executable': value}}
                          for value in ['pb.exe', 'C:\\tools\\other.exe', 'C:\\tools\\pb.exe\nignored', 7])]:
            with self.subTest(receipt=receipt), self.assertRaises(ValueError):
                windows_executable(receipt)




SESSION_BOUNDARY_FIXTURE = r'''
import json, os, shlex, subprocess, sys
from pathlib import Path
path=Path(os.environ['FIXTURE_STATE'])
args=shlex.split(os.environ['REMOTE_COMMAND'])
if sys.argv[1]=='terminal':
    path.write_text(json.dumps({'sessions':[
      {'id':'session_owned','name':args[4],'state':'running','is_default':False},
      {'id':'session_foreign','name':'unrelated','state':'running','is_default':False},
      {'id':'session_default','name':'default','state':'running','is_default':True}], 'mutations':[]}))
    print('TERMINAL_FAIL' if int(os.environ['TERMINAL_EXIT']) else 'TERMINAL_OK')
    sys.exit(int(os.environ['TERMINAL_EXIT']))
sys.exit(subprocess.run([sys.executable,os.environ['SUITE_DIR']+'/session_cleanup.py',*args[2:]]).returncode)
'''

SESSION_PB_FIXTURE = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
path=Path(os.environ['FIXTURE_STATE'])
state=json.loads(path.read_text())
action=sys.argv[2]
fault=os.environ['SESSION_FAULT']
environment={'id':'machine_owned'}
if action=='list':
    print(json.dumps({'version':'1','environment':environment,'sessions':state['sessions']}))
    sys.exit(0)
session=sys.argv[4]
if session!='session_owned':
    print('PRIVATE_SESSION_DETAIL',file=sys.stderr)
    sys.exit(9)
if '--yes' not in sys.argv:
    print(json.dumps({'ok':False,'error':{'code':'confirmation_required'}}))
    sys.exit(2)
state['mutations'].append(action+':'+session)
if action=='close':
    state['sessions'][0]['state']='closed'
    receipt={'state':'closed'}
else:
    receipt={'deleted':True}
    if fault!='failed_delete': state['sessions']=[s for s in state['sessions'] if s['id']!=session]
path.write_text(json.dumps(state))
print(json.dumps({'version':'1','environment':environment,
                  'session_id':'session_other' if fault=='foreign_ack' else session,**receipt}))
sys.exit(7 if action=='delete' and fault=='failed_delete' else 0)
'''

class RemoteTimeout(unittest.TestCase):
    def test_macos_has_no_timeout_words_and_linux_keeps_them(self):
        import remote_timeout
        for system, words in (('Darwin\n', []), ('Linux\n', ['timeout', '120'])):
            remote_timeout.timeout_words.cache_clear()
            done = SimpleNamespace(returncode=0, stdout=system)
            with patch('remote_timeout.subprocess.run', return_value=done):
                self.assertEqual(remote_timeout.timeout_words('ssh host'), words)


class TransferFixtures(unittest.TestCase):
    def test_multi_file_send_uses_an_incompressible_50_mib_fixture(self):
        import hashlib
        import zlib
        import transfer_lifecycle

        def send(_binary, _command, *args, timeout):
            files = [pathlib.Path(name) for name in args[:-3]]
            large, = [path for path in files if path.name.endswith('-large.bin')]
            data = large.read_bytes()
            self.assertEqual(50 << 20, len(data))
            self.assertGreater(len(zlib.compress(data, level=1)), len(data) * 0.99)
            digests.update((path.name, hashlib.sha256(path.read_bytes()).hexdigest()) for path in files)
            return {'transfers': [{} for _ in files]}

        def remote(_binary, _command, _target, _separator, _python, _flag, script):
            if 'PB_MULTI_FILE_VERIFIED' in script:
                self.assertTrue(digests)
                self.assertIn(repr(digests), script)
                return b'PB_MULTI_FILE_VERIFIED\n', b''
            return b'', b''

        digests = {}
        with (patch.object(sys, 'argv', ['transfer_lifecycle.py', 'fixture-target']),
              patch.object(transfer_lifecycle, 'registration', return_value={}),
              patch.object(transfer_lifecycle.winhost, 'device', return_value=None),
              patch.object(transfer_lifecycle.windows_target, 'is_windows', return_value=False),
              patch.object(transfer_lifecycle, 'invoke', side_effect=send),
              patch.object(transfer_lifecycle, 'run', side_effect=remote),
              patch('builtins.print')):
            transfer_lifecycle.main()


class UpdateSurvivalMarkers(unittest.TestCase):
    def test_typed_shell_markers_are_split_so_the_echo_cannot_match(self):
        import re
        source = pathlib.Path(__file__).with_name('update_survival.py').read_text()
        typed = re.findall(r"held\.send\(\"printf '[^\"]*", source)  # the Windows line is windows_target.typed_marker
        self.assertEqual(len(typed), 1)
        for line in typed:
            self.assertNotRegex(line, r"PB_[A-Z]+_%s")

    class FakeSender:
        def __init__(self, clock, finish_at):
            self.clock, self.finish_at, self.killed = clock, finish_at, False

        def wait(self, timeout):
            if self.clock[0] + timeout >= self.finish_at:
                self.clock[0] = self.finish_at
                return 0
            self.clock[0] += timeout
            raise subprocess.TimeoutExpired('send', timeout)

        def stdout(self):
            return b''

        def stderr(self):
            return b''

        def kill(self):
            self.killed = True

    def test_a_slow_transfer_that_keeps_committing_is_waited_for(self):
        import update_survival
        clock = [0.0]
        sender = self.FakeSender(clock, finish_at=40 * 60)  # 2 x 600 MiB at ~0.5 MiB/s: far past the old 10 minutes
        code = update_survival.wait_sender(sender, lambda: int(clock[0]) * 500_000, clock=lambda: clock[0])
        self.assertEqual(code, 0)
        self.assertFalse(sender.killed)

    def test_a_transfer_that_stops_committing_fails_as_stalled(self):
        import update_survival
        clock = [0.0]
        sender = self.FakeSender(clock, finish_at=10 ** 9)
        progress = lambda: min(int(clock[0]), 120) * 1000  # commits for two minutes, then nothing
        with self.assertRaisesRegex(RuntimeError, 'made no progress for 300 s .*committed 120000 bytes'):
            update_survival.wait_sender(sender, progress, clock=lambda: clock[0])
        self.assertTrue(sender.killed)
        self.assertLess(clock[0], 120 + update_survival.STALL_SECONDS + 2 * update_survival.POLL_SECONDS)

    def test_a_failing_listing_counts_as_no_progress(self):
        import update_survival
        clock = [0.0]
        sender = self.FakeSender(clock, finish_at=10 ** 9)

        def progress():
            raise RuntimeError('listing failed')
        with self.assertRaisesRegex(RuntimeError, 'made no progress'):
            update_survival.wait_sender(sender, progress, clock=lambda: clock[0])

    def test_update_continuity_markers_are_split_too(self):
        import re
        source = pathlib.Path(__file__).with_name('update_continuity.py').read_text()
        typed = re.findall(r"terminal\.send\(\"[^\"]*printf '[^\"]*", source)  # the Windows line is windows_target.typed_marker
        self.assertEqual(len(typed), 1)
        for line in typed:
            self.assertNotRegex(line, r"PB_[A-Z]+_%s")
    def test_owners_reads_session_owner_generations_from_ps_output(self):
        import update_continuity
        listing = ("  101 /sbin/launchd\n"
                   "  202 /p/pins/aa/pb daemon __runtime-session-owner --generation g1\n"
                   "  203 /p/pins/bb/pb daemon __runtime-session-owner --generation g2\n"
                   "  204 /p/pins/bb/pb daemon __runtime-carrier --generation g2\n")
        with patch('update_continuity.subprocess.run', return_value=SimpleNamespace(returncode=0, stdout=listing)) as run:
            self.assertEqual(update_continuity.owners(), {'g1': ['202'], 'g2': ['203']})
        self.assertEqual(run.call_args.args[0][:3], ['ps', '-U', str(os.getuid())])  # one account's owners only

class SkewCheckScript(unittest.TestCase):
    def test_a_fresh_runner_a_private_cache_and_a_preflight_that_fails_before_anything_runs(self):
        # Three host problems held 2026.11.20.0 three times: a full disk, a shared Go cache cleaned mid-build, a 80/443 clash.
        text = (HERE / 'skew_check.sh').read_text()
        self.assertNotIn('linuxpool', text)  # the host is given (argument, SKEW_HOST or targets.json), never started here
        self.assertIn('SKEW_HOST', text)
        self.assertIn('export GOCACHE=$(mktemp -d', (HERE / 'skew_run.sh').read_text())  # the stages moved to skew_run.sh (also run by tools/ci-job.sh skew)
        for need in ('docker info', '.pb-test-pg-dsn', '(80|443)', '-ge 20'):
            self.assertIn(need, text)
        self.assertLess(text.index('PREFLIGHT\n'), text.index('rsync -az'))  # before anything is copied or built

    def test_the_port_check_flags_the_bridge_and_wildcards_only(self):
        line = next(l for l in (HERE / 'skew_check.sh').read_text().splitlines() if l.startswith('busy=$(ss'))
        awk = line.split("awk -v gw=\"$gw\" '")[1].rsplit("'", 1)[0]
        ss = 'tcp LISTEN 0 4096 10.0.0.76:443 0.0.0.0:*\nudp UNCONN 0 0 172.17.0.1:443 0.0.0.0:*\ntcp LISTEN 0 4096 *:80 *:*\ntcp LISTEN 0 4096 0.0.0.0:8443 0.0.0.0:*\n'
        out = subprocess.run(['awk', '-v', 'gw=172.17.0.1', awk], input=ss, capture_output=True, text=True, check=True).stdout
        self.assertEqual(out.strip().splitlines(), ['udp 172.17.0.1:443', 'tcp *:80'])


if __name__ == '__main__':
    unittest.main()
