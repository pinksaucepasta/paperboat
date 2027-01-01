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


class SmokeReceipts(unittest.TestCase):
    def setUp(self):
        settings = patch.dict(os.environ, PB_DEV_TARGETS_FILE=str(HERE / 'targets.example.json'))
        settings.start()
        self.addCleanup(settings.stop)


    def test_private_https_reads_the_domain_where_local_access_show_reports_it(self):
        # `pb config local-access show --json` carries the domain at the top level, beside local_access (the machine guard
        # owns it).
        import private_access
        with tempfile.TemporaryDirectory() as directory:
            fake = pathlib.Path(directory) / 'pb'
            fake.write_text('#!/bin/sh\necho \'{"ok":true,"data":{"path":"/c.json","domain":"example.test",'
                            '"local_access":{"service_aliases":[]}}}\'\n')
            fake.chmod(0o700)
            self.assertEqual(private_access.local_access_domain(fake), 'example.test')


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
                     'step=carrier_dial state=ready duration_ms=2900', 'pb daemon restart took 4.40s'):
            self.assertIn(text, message)
        self.assertIn('attempt at +0.00s took 2.95s: exit 0', out.getvalue())  # a passing leg's timing is printed too
        self.assertIn('PASS exec self 3.0s', out.getvalue())
        self.assertIn('Events $since', e.DEVICE_LEGS)  # every leg reads its daemon events
        self.assertIn('stderr before the kill', e.DEVICE_LEGS)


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


if __name__ == '__main__':
    unittest.main()
