"""Modal sandboxes as device hosts (fixtures/modal_host.py): the guard, the worker's answers, claim and release, the
alias files, the host budget and the plan. No Modal, no ssh: the worker call and the ssh probe are faked."""
import ast
import json
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core import meta, platforms as P, plan as plans, verdict as V
from e2e.fixtures import hostbudget, modal_host, pool
from e2e.platforms import guard
from e2e.platforms.modal import ModalDevice

NAME = 'modal-abc123def456'
ANSWER = {'id': 'sb-ABC123def456', 'host': 'r1.modal.host', 'port': 4242, 'host_key': 'ssh-ed25519 AAAAkey'}


class FakeT:
    def __init__(self):
        self.leftovers, self.logs, self.notes = [], [], {}
        self.redact = lambda text: text

    def log(self, text):
        self.logs.append(text)

    def note(self, key, value):
        self.notes[key] = value


class Calls:
    """modal_host.call replaced: records (command, request) and answers from `answers`."""

    def __init__(self, case, terminate_fails=0):
        self.made, self.terminate_fails = [], terminate_fails
        self.directory = Path(tempfile.mkdtemp())
        for owner, target, new in ((modal_host, 'call', self.call), (modal_host, 'CONF_DIR', self.directory),
                                   (guard, 'MODAL_SSH_DIR', self.directory),
                                   (modal_host, 'public_key', lambda: 'ssh-ed25519 AAAApub')):
            patch = mock.patch.object(owner, target, new)
            patch.start()
            case.addCleanup(patch.stop)
        probe = mock.patch.object(modal_host.SshHost, 'probe', return_value=True)
        probe.start()
        case.addCleanup(probe.stop)
        sleep = mock.patch.object(modal_host.time, 'sleep')
        sleep.start()
        case.addCleanup(sleep.stop)
        modal_host._held = 0

    def call(self, command, request, timeout):
        self.made.append((command, request))
        if command == 'terminate' and self.terminate_fails:
            self.terminate_fails -= 1
            raise V.SetupError('modal terminate: boom')
        return dict(ANSWER) if command == 'create' else {'terminated': True}


class Guard(unittest.TestCase):
    def test_a_sandbox_is_golden_only_under_its_own_name_at_a_modal_address(self):
        with mock.patch.object(guard, 'configured_hostname', return_value='r1.modal.host'):
            guard.require_golden(NAME, NAME)
            with self.assertRaisesRegex(V.SetupError, 'only under its own name'):
                guard.require_golden(NAME, 'other')
        for address in ('oracle.example.test', NAME, 'modal.host.evil.test'):
            with mock.patch.object(guard, 'configured_hostname', return_value=address):
                with self.assertRaisesRegex(V.SetupError, 'does not lead to a .modal.host address'):
                    guard.require_golden(NAME, NAME)

    def test_a_sandbox_is_wipeable_without_asking_it_who_it_is(self):
        host = mock.MagicMock(claimed_as=NAME, alias=NAME)
        with mock.patch.object(guard, 'configured_hostname', return_value='r1.modal.host'):
            guard.require_wipeable(host)
        host.run.assert_not_called()

    def test_lane_hosts_and_look_alikes_stay_refused(self):
        for name in ('modal-short', 'modal-UPPER12345', 'modal-abc123def456/x', 'anvit-1', 'modal'):
            with self.assertRaises(V.SetupError):
                guard.require_golden(name, name)

    def test_no_lease_is_needed_from_a_sandbox(self):
        self.assertIsNone(pool.require_lease(mock.MagicMock(), NAME, 3600))


class OwnSshConfig(unittest.TestCase):
    def test_every_ssh_call_for_a_sandbox_names_the_harness_file_and_nothing_else_is_read(self):
        calls = Calls(self)
        claim = modal_host.take(FakeT(), P.DEBIAN, 1000, 'x')
        conf = calls.directory / f'{NAME}.conf'
        with mock.patch.object(guard, 'configured_hostname', return_value='r1.modal.host') as asked:
            host = pool.golden_host(NAME)
        self.assertEqual(host.argv('true')[0], 'ssh')
        pairs = [host.options[i:i + 2] for i in range(len(host.options))]
        self.assertIn(['-F', str(conf)], pairs)
        asked.assert_called_once_with(NAME, ['-F', str(conf)])
        self.assertEqual(guard.modal_ssh_options('linuxpool-1'), [])  # pool hosts keep the default configuration
        claim.release()

    def test_the_files_are_private_hold_no_key_and_go_with_the_sandbox(self):
        calls = Calls(self)
        claim = modal_host.take(FakeT(), P.DEBIAN, 1000, 'x')
        for name in (f'{NAME}.conf', f'{NAME}.known'):
            self.assertEqual((calls.directory / name).stat().st_mode & 0o777, 0o600, name)
        text = (calls.directory / f'{NAME}.conf').read_text()
        self.assertNotIn('PRIVATE KEY', text)
        self.assertIn(f'IdentityFile {modal_host.SSH_KEY}', text)  # the path, never the key
        claim.release()
        self.assertEqual(list(calls.directory.iterdir()), [])

    def test_sweep_removes_every_sandbox_file(self):
        calls = Calls(self)
        (calls.directory / 'modal-abc123def456.conf').write_text('x')
        modal_host.sweep()
        self.assertEqual(list(calls.directory.iterdir()), [])

    def test_the_build_goes_over_the_sandbox_host_not_the_shared_staging_script(self):
        directory = Path(tempfile.mkdtemp())
        (directory / 'pb-linux-amd64').write_bytes(b'binary')
        manifest = directory / 'manifest.json'
        manifest.write_text('{}')
        host = mock.MagicMock()
        host.run.return_value = mock.MagicMock(code=0, stdout='x86_64\n', stderr='', output='x86_64')
        host.run.return_value.ok.return_value = host.run.return_value
        device = ModalDevice('l', P.DEBIAN, host)
        with mock.patch('e2e.platforms.modal.ContainerDevice.create'), \
                mock.patch.object(ModalDevice, '_packages'):
            device._copy_build(manifest)
        sent = [call for call in host.run.call_args_list if call.kwargs.get('input')]
        self.assertEqual(len(sent), 1)
        import gzip
        self.assertEqual(gzip.decompress(sent[0].kwargs['input']), b'binary')
        self.assertIn('gunzip > /tmp/pb-new', sent[0].args[0])


class Worker(unittest.TestCase):
    def test_call_takes_the_last_json_line_and_turns_an_error_into_setup_fail(self):
        def run(out, code=0):
            return mock.patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], code, out, 'warn'))
        with run('deprecation noise\n{"id": "sb-1"}\n'):
            self.assertEqual(modal_host.call('create', {}, 5), {'id': 'sb-1'})
        with run('{"error": "RuntimeError: nope"}\n', 1), self.assertRaisesRegex(V.SetupError, 'RuntimeError: nope'):
            modal_host.call('create', {}, 5)
        with run('', 1), self.assertRaisesRegex(V.SetupError, 'no answer'):
            modal_host.call('create', {}, 5)

    def test_the_request_carries_no_credential(self):
        with mock.patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, '{}', '')) as run:
            modal_host.call('create', {'public_key': 'ssh-ed25519 AAAApub'}, 5)
        self.assertNotRegex(json.dumps(run.call_args[0][0]), r'(?i)token|secret|MODAL_TOKEN')

    def test_the_worker_never_reads_a_credential_and_stays_in_its_own_app(self):
        source = (Path(modal_host.__file__).with_name('modal_worker.py')).read_text()
        tree = ast.parse(source)
        del tree.body[0]  # the module docstring says what it never does
        code = ast.unparse(tree)
        self.assertNotRegex(code, r'MODAL_TOKEN|\.modal\.toml|token_id|token_secret|open\(|environ')
        self.assertIn("APP = 'paperboat-e2e'", source)
        self.assertEqual(source.count('Sandbox.list('), 1)
        self.assertIn('Sandbox.list(app_id=app.app_id', source)  # never a listing of the whole workspace
        self.assertIn('HARD_TIMEOUT_MAX', source)


class ClaimAndRelease(unittest.TestCase):
    def test_take_starts_one_sandbox_with_a_hard_timeout_and_writes_a_pinned_alias(self):
        calls, t = Calls(self), FakeT()
        claim = modal_host.take(t, P.DEBIAN, 1000, 'golden G-12 x')
        self.assertEqual(claim.name, NAME)
        command, request = calls.made[0]
        self.assertEqual((command, request['image'], request['timeout']), ('create', 'debian:13', 1000 + modal_host.MARGIN))
        conf = modal_host.conf_path(NAME).read_text()
        self.assertRegex(conf, r'Host modal-abc123def456\n\s+HostName r1.modal.host\n\s+Port 4242\n\s+User root')
        self.assertIn('StrictHostKeyChecking yes', conf)
        self.assertEqual((modal_host.CONF_DIR / f'{NAME}.known').read_text(), '[r1.modal.host]:4242 ssh-ed25519 AAAAkey\n')
        self.assertIn(f'modal_claim_seconds_{NAME}', t.notes)

    def test_release_terminates_once_and_removes_the_alias(self):
        calls, t = Calls(self), FakeT()
        claim = modal_host.take(t, P.UBUNTU, 1000, 'x')
        claim.release()
        claim.release()
        self.assertEqual([c for c, _ in calls.made].count('terminate'), 1)
        self.assertEqual(calls.made[-1], ('terminate', {'id': ANSWER['id']}))
        self.assertFalse(modal_host.conf_path(NAME).exists())
        self.assertEqual(t.leftovers, [])

    def test_a_terminate_that_fails_is_tried_again_and_then_listed_loudly(self):
        calls, t = Calls(self, terminate_fails=1), FakeT()
        modal_host.take(t, P.DEBIAN, 1000, 'x').release()
        self.assertEqual([c for c, _ in calls.made].count('terminate'), 2)
        self.assertEqual(t.leftovers, [])
        calls, t = Calls(self, terminate_fails=9), FakeT()
        modal_host.take(t, P.DEBIAN, 1000, 'x').release()
        self.assertEqual([c for c, _ in calls.made].count('terminate'), modal_host.TERMINATE_TRIES)
        self.assertIn(modal_host.LOUD, t.leftovers[0])
        self.assertIn(ANSWER['id'], t.leftovers[0])

    def test_a_sandbox_whose_ssh_never_answers_is_ended(self):
        calls, t = Calls(self), FakeT()
        with mock.patch.object(modal_host.SshHost, 'probe', return_value=False), \
                mock.patch.object(modal_host, 'SSH_WAIT', -1), \
                self.assertRaisesRegex(V.SetupError, 'did not answer over ssh'):
            modal_host.take(t, P.DEBIAN, 1000, 'x')
        self.assertIn('terminate', [c for c, _ in calls.made])
        self.assertFalse(modal_host.conf_path(NAME).exists())

    def test_the_cap_and_the_platforms_without_an_image_are_refused_before_anything_starts(self):
        calls, t = Calls(self), FakeT()
        with self.assertRaisesRegex(V.SetupError, 'no Modal image'):
            modal_host.take(t, P.ALPINE, 1000, 'x')
        with mock.patch.dict('os.environ', {'E2E_MODAL_MAX': '1'}):
            first = modal_host.take(t, P.DEBIAN, 1000, 'x')
            with self.assertRaisesRegex(V.SetupError, 'E2E_MODAL_MAX'):
                modal_host.take(t, P.DEBIAN, 1000, 'x')
            first.release()
            modal_host.take(t, P.DEBIAN, 1000, 'x').release()  # the place came back
        self.assertEqual([c for c, _ in calls.made].count('create'), 2)

    def test_a_create_that_fails_gives_its_place_back(self):
        calls, t = Calls(self), FakeT()
        with mock.patch.object(modal_host, 'call', side_effect=V.SetupError('modal create: no capacity')):
            with self.assertRaises(V.SetupError):
                modal_host.take(t, P.DEBIAN, 1000, 'x')
        self.assertEqual(modal_host._held, 0)


class Budget(unittest.TestCase):
    def test_container_devices_claim_no_pool_host_on_modal_and_nothing_changes_without_it(self):
        test = meta.Test('G-12', 't', (P.DEBIAN,), ('x',), 900, ('account', 'devices:2'), {'x': 'x'}, False, 'm', None)
        with mock.patch.dict('os.environ', {'E2E_MODAL': '1'}):
            on = hostbudget.linux_need(test, P.DEBIAN), hostbudget.linux_need(test, P.LINUX)
        off = hostbudget.linux_need(test, P.DEBIAN), hostbudget.linux_need(test, P.LINUX)
        self.assertEqual(on, (1, 1))   # the browser runner only: every Linux machine is a sandbox under E2E_MODAL
        self.assertEqual(off, (3, 3))
        reboot = meta.collect()['G-47']  # a real reboot: the row keeps real hosts (plan.ROWS[...].real)
        plain = hostbudget.linux_need(reboot, P.LINUX)
        with mock.patch.dict('os.environ', {'E2E_MODAL': '1'}):
            self.assertEqual(hostbudget.linux_need(reboot, P.LINUX), plain, 'a real row asks the pool as before')
            self.assertTrue(modal_host.wants(P.LINUX, meta.collect()['G-13']))
            self.assertFalse(modal_host.wants(P.ALPINE, meta.collect()['G-07']), 'alpine has no Modal image')
            alpine = meta.Test('G-12', 't', (P.ALPINE,), ('x',), 900, ('account', 'devices:2'), {'x': 'x'}, False, 'm', None)
            self.assertEqual(hostbudget.linux_need(alpine, P.ALPINE), 3, 'alpine claims pool hosts, not sandboxes')
            self.assertFalse(modal_host.wants(P.LINUX, reboot))
        self.assertFalse(modal_host.wants(P.LINUX, meta.collect()['G-13']), 'without E2E_MODAL nothing moves')


class Plan(unittest.TestCase):
    def tearDown(self):
        plans.MODAL = False

    def test_modal_boxes_hold_sandboxes_not_pool_hosts(self):
        test = next(t for t in meta.collect().values() if plans.ROWS[t.id].box and any(n.startswith('devices:') for n in t.needs))
        plans.MODAL = False
        plain = plans.hosts_of(test, P.LINUX, box=True)
        plans.MODAL = True
        modal = plans.hosts_of(test, P.LINUX, box=True)
        self.assertNotIn('modal', plain)
        self.assertGreater(modal['modal'], 0)
        self.assertLess(modal['linux'], plain['linux'])
        self.assertEqual(plans.pool_sizes()['modal'], plans.MODAL_SLOTS)

    def test_a_row_that_keeps_real_hosts_holds_no_sandbox(self):
        test = meta.collect()['G-47']
        self.assertTrue(plans.ROWS['G-47'].real and plans.ROWS['G-32'].real)
        plans.MODAL = True
        self.assertNotIn('modal', plans.hosts_of(test, P.LINUX))
        self.assertIn('modal', plans.hosts_of(meta.collect()['G-13'], P.LINUX))


class Shim(unittest.TestCase):
    def test_the_docker_shim_is_valid_sh_and_does_only_the_verbs_the_container_driver_uses(self):
        shim = Path(modal_host.SHIM)
        subprocess.run(['sh', '-n', str(shim)], check=True)
        verbs = set(re.findall(r'^([a-z]+(?:\|[a-z]+)*)\)', shim.read_text(), re.MULTILINE))
        self.assertTrue({'info|pull', 'run', 'exec', 'cp', 'rm', 'ps', 'inspect', 'logs', 'image'} <= verbs, verbs)
        self.assertNotIn('restart', verbs)  # a sandbox cannot be restarted: that row is not eligible


if __name__ == '__main__':
    unittest.main()
