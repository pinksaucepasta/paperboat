"""G-45 (network drop, a 5 minute blip and UDP blocked on Linux): the smoke wrapper's receipt mapping, its command and staging,
the row's step asserts on failing receipts, and the row's registration. Fake devices only; no machine is touched."""
import contextlib
import inspect
import json
import unittest
from types import SimpleNamespace

from e2e.core import config, meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g45
from e2e.suites.golden import g45_network as g45


class FakeT:
    """The parts of the test context the row's asserts use: check/equal raise on a false condition, like a failed step."""

    def __init__(self):
        self.notes = []

    def check(self, condition, message):
        if not condition:
            raise V.CheckFailed(message)

    def equal(self, got, want, what):
        if got != want:
            raise V.CheckFailed(f'{what}: got {got!r}, want {want!r}')

    @contextlib.contextmanager
    def step(self, what, independent=False):
        yield


class FakeDevice:
    """A Linux machine whose sh() records each script and answers with a fixed exit code and output."""

    def __init__(self, code=0, output=''):
        self.code, self.output, self.scripts, self.timeouts = code, output, [], []
        self.workdir = '/work/cell'
        self.is_windows = False

    def sh(self, script, timeout=60, input=None, env=None):
        self.scripts.append(script)
        self.timeouts.append(timeout)
        result = SimpleNamespace(code=self.code, stdout=self.output, stderr='', output=self.output)
        result.ok = lambda: result
        return result


def line(**fields):
    return json.dumps(fields)


class Receipts(unittest.TestCase):
    def test_the_last_line_naming_the_check_is_its_receipt(self):
        output = '\n'.join([line(check='other', status='FAIL'), 'noise', line(check='net-blip', status='FAIL', n=1),
                            line(check='net-blip', status='PASS', n=2), 'trailing text'])
        self.assertEqual(smoke_g45.receipt(output, 'net-blip'), {'check': 'net-blip', 'status': 'PASS', 'n': 2})

    def test_no_receipt_for_the_check_is_none(self):
        self.assertIsNone(smoke_g45.receipt(line(check='network-drop', status='PASS'), 'udp-blocked'))

    def test_a_pass_needs_exit_zero_and_a_pass_receipt(self):
        output = line(check='udp-blocked', status='PASS', block_removed=True)
        self.assertEqual(smoke_g45.judge(0, output, 'udp-blocked')['block_removed'], True)

    def test_a_check_that_reports_fail_fails_the_step(self):
        with self.assertRaises(V.CheckFailed) as caught:
            smoke_g45.judge(0, line(check='net-blip', status='FAIL', exec_after_s=None), 'net-blip')
        self.assertIn('did not pass', str(caught.exception))

    def test_a_nonzero_exit_fails_even_with_a_pass_receipt(self):
        with self.assertRaises(V.CheckFailed):
            smoke_g45.judge(1, line(check='net-blip', status='PASS'), 'net-blip')

    def test_no_receipt_at_all_fails_with_the_tail_of_the_output(self):
        with self.assertRaises(V.CheckFailed) as caught:
            smoke_g45.judge(1, 'Traceback: needs sudo without a prompt for iptables', 'network-drop')
        self.assertIn('needs sudo', str(caught.exception))


class Wiring(unittest.TestCase):
    def test_the_check_runs_in_its_directory_with_its_own_tmpdir_and_the_arguments_quoted(self):
        text = smoke_g45.command('/work/cell/smoke', 'net_blip', ['smoke-target', '--down-seconds', 300])
        self.assertIn("cd /work/cell/smoke", text)
        self.assertIn('TMPDIR="$PWD/tmp"', text)
        self.assertIn("python3 net_blip.py smoke-target --down-seconds 300", text)
        self.assertIn('exit $code', text)

    def test_the_wrapper_passes_the_check_its_arguments_and_timeout(self):
        device = FakeDevice(output=line(check='net-blip', status='PASS', exec_after_s=4.0))
        found = smoke_g45.run(device, '/work/cell/smoke', 'net_blip', ['smoke-target', '--down-seconds', 300],
                              'net-blip', 1200)
        self.assertEqual(found['exec_after_s'], 4.0)
        self.assertIn('net_blip.py smoke-target --down-seconds 300', device.scripts[0])
        self.assertEqual(device.timeouts, [1200])

    def test_stage_copies_the_checks_and_what_they_import(self):
        device = FakeDevice()
        self.assertEqual(smoke_g45.stage(device, 'network_drop', 'net_blip', 'udp_blocked'), '/work/cell/smoke')
        self.assertEqual(len(device.scripts), 2)  # the copy, then the python3 check
        names = smoke_g45.closure('network_drop', 'net_blip', 'udp_blocked')
        for needed in ('network_drop', 'net_blip', 'udp_blocked', 'session_cleanup', 'terminal_lifecycle', 'winhost',
                       'install_lifecycle'):
            self.assertIn(needed, names)
        self.assertNotIn('rebind', names)  # not wrapped: it needs a Docker lab

    def test_stage_copies_the_refusal_helper_executable(self):
        import base64, io, tarfile, tempfile, pathlib
        helper = pathlib.Path(tempfile.mkdtemp()) / 'built'
        helper.write_bytes(b'\x7fELF')
        sent = []
        device = FakeDevice()
        run = device.sh
        device.sh = lambda script, timeout=60, input=None, env=None: (sent.append(input), run(script, timeout, input, env))[1]
        smoke_g45.stage(device, 'net_blip', files=[(smoke_g45.HELPER, helper)])
        with tarfile.open(fileobj=io.BytesIO(base64.b64decode(sent[0])), mode='r:gz') as archive:
            member = archive.getmember(smoke_g45.HELPER)
            self.assertEqual(member.mode, 0o755)
            self.assertEqual(archive.extractfile(member).read(), b'\x7fELF')

    def test_the_helper_is_not_built_for_an_architecture_it_has_no_build_for(self):
        with self.assertRaises(V.SetupError):
            smoke_g45.build_helper(FakeDevice(output='riscv64'))

    def test_closure_refuses_a_check_that_is_not_there(self):
        with self.assertRaises(V.SetupError):
            smoke_g45.closure('no_such_check_for_g45')


class Asserts(unittest.TestCase):
    def test_a_drop_that_came_back_in_the_same_shell_once_passes(self):
        g45.drop_asserts(FakeT(), {'same_shell': True, 'input_exactly_once': True})

    def test_a_drop_that_changed_the_shell_fails(self):
        with self.assertRaises(V.CheckFailed):
            g45.drop_asserts(FakeT(), {'same_shell': False, 'input_exactly_once': True})

    def test_a_blip_that_recovers_within_the_bound_passes(self):
        g45.blip_asserts(FakeT(), {'exec_while_down': False, 'doctor_while_down': 'unhealthy',
                                   'exec_after_s': 4.0, 'terminal_after_s': 9.5, 'peer_streams_after': 2})

    def test_a_blip_without_the_recovery_event_fails_and_names_it_and_the_seconds(self):
        for missing in ({}, {'peer_streams_after': 0}, {'peer_streams_after': None}):
            with self.assertRaises(V.CheckFailed, msg=missing) as caught:
                g45.blip_asserts(FakeT(), {'exec_while_down': False, 'doctor_while_down': 'unhealthy',
                                           'exec_after_s': 4.0, 'terminal_after_s': 9.5, **missing})
            self.assertIn('peer_stream_opened', str(caught.exception))
            self.assertIn('peer_stream.go:172', str(caught.exception))
            self.assertIn('exec took 4.0 s', str(caught.exception))

    def test_a_blip_that_recovers_too_late_fails_on_the_bound(self):
        with self.assertRaises(V.CheckFailed) as caught:
            g45.blip_asserts(FakeT(), {'exec_while_down': False, 'doctor_while_down': 'unhealthy',
                                       'exec_after_s': 45.0, 'terminal_after_s': 9.5, 'peer_streams_after': 1})
        self.assertIn('took 45.0', str(caught.exception))

    def test_a_doctor_that_says_healthy_during_the_blip_fails(self):
        with self.assertRaises(V.CheckFailed):
            g45.blip_asserts(FakeT(), {'exec_while_down': False, 'doctor_while_down': 'healthy',
                                       'exec_after_s': 4.0, 'terminal_after_s': 9.5, 'peer_streams_after': 1})

    def test_a_forced_refusal_that_was_entered_and_cleared_and_recovered_passes(self):
        g45.refusal_asserts(FakeT(), {'forced_refusal': True, 'refused_fence_entries': 1, 'refused_fence_clears': 1, 'exec_while_down': False,
                                      'doctor_while_down': 'unhealthy', 'exec_after_s': 9.0, 'terminal_after_s': 19.0, 'peer_streams_after': 1})

    def test_no_refusal_fence_entry_fails_the_step(self):
        whole = {'forced_refusal': True, 'refused_fence_entries': 1, 'refused_fence_clears': 1, 'exec_while_down': False,
                 'doctor_while_down': 'unhealthy', 'exec_after_s': 9.0, 'terminal_after_s': 19.0, 'peer_streams_after': 1}
        for broken in ({'refused_fence_entries': 0}, {'refused_fence_entries': None}, {'forced_refusal': False}):
            with self.assertRaises(V.CheckFailed, msg=broken):
                g45.refusal_asserts(FakeT(), {**whole, **broken})
        absent = {key: value for key, value in whole.items() if key != 'refused_fence_entries'}  # a plain blip's receipt has none
        with self.assertRaises(V.CheckFailed):
            g45.refusal_asserts(FakeT(), absent)

    def test_the_clearing_of_the_fence_is_measured_but_not_asserted_on_linux(self):
        g45.refusal_asserts(FakeT(), {'forced_refusal': True, 'refused_fence_entries': 1, 'refused_fence_clears': 0, 'exec_while_down': False,
                                      'doctor_while_down': 'degraded', 'exec_after_s': 20.7, 'terminal_after_s': 23.6, 'peer_streams_after': 2})

    def test_a_forced_refusal_recovering_too_late_fails(self):
        with self.assertRaises(V.CheckFailed):
            g45.refusal_asserts(FakeT(), {'forced_refusal': True, 'refused_fence_entries': 1, 'refused_fence_clears': 1, 'exec_while_down': False,
                                          'doctor_while_down': 'unhealthy', 'exec_after_s': 9.0, 'terminal_after_s': 60.0, 'peer_streams_after': 1})

    def test_udp_recovery_needs_the_block_removed_and_the_identity_unchanged(self):
        g45.udp_asserts(FakeT(), {'block_removed': True, 'enrollment_unchanged': True})
        with self.assertRaises(V.CheckFailed):
            g45.udp_asserts(FakeT(), {'block_removed': False, 'enrollment_unchanged': True})
        with self.assertRaises(V.CheckFailed):
            g45.udp_asserts(FakeT(), {'block_removed': True, 'enrollment_unchanged': False})


class Row(unittest.TestCase):
    def test_registered_on_linux_with_two_machines_and_its_sabotage_switches(self):
        test = meta.load('G-45')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(len(test.asserts), 4)
        self.assertEqual(set(test.breaks), {'no-drop', 'no-refusal', 'target-offline'})
        self.assertIn('devices:2', test.needs)
        self.assertIn('G-45', meta.IDS)

    def test_the_machines_are_claimed_before_the_first_step(self):
        source = inspect.getsource(g45.run)
        self.assertLess(source.index('common.pairs('), source.index('t.step('))

    def test_the_client_cut_script_that_network_drop_runs_next_to_itself_is_staged(self):
        self.assertTrue(smoke_g45.CUT_SCRIPT[1].is_file())
        self.assertIn('CUT_SCRIPT', inspect.getsource(g45.run))
        self.assertIn(smoke_g45.CUT_SCRIPT[0], (config.DEVICE_SMOKE / 'network_drop.py').read_text())

    def test_the_wrapper_reads_its_checks_from_the_device_smoke_folder(self):
        self.assertTrue((config.DEVICE_SMOKE / 'network_drop.py').is_file())
        self.assertTrue((config.DEVICE_SMOKE / 'net_blip.py').is_file())
        self.assertTrue((config.DEVICE_SMOKE / 'udp_blocked.py').is_file())


if __name__ == '__main__':
    unittest.main()
