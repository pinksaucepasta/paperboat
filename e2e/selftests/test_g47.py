"""G-47 (restart, reboot, sleep/wake): registered, the smoke receipts judged as the golden step needs, the reboot targets
chosen, and the boot-id and reboot commands per platform. Fake devices only."""
import unittest
from types import SimpleNamespace

from e2e.core import meta, platforms as P, verdict as V
from e2e.fixtures import smoke_g47 as smoke
from e2e.suites.golden import g47_restart_reboot as g47


class Device(SimpleNamespace):
    @property
    def is_windows(self):
        return self.platform == P.WINDOWS


def device(label, platform):
    return Device(label=label, platform=platform, name=label)


class Row(unittest.TestCase):
    def test_registered_on_the_three_hosts_as_an_own_row_with_a_sabotage_switch_per_leg(self):
        test = meta.load('G-47')
        self.assertIn('G-47', meta.IDS)
        self.assertEqual(tuple(test.platforms), P.HOSTS)
        self.assertEqual(test.needs, ('account', 'devices:2'))
        self.assertEqual(set(test.breaks), {'target-offline', 'reboot-skipped'})

    def test_sleep_wake_is_a_recorded_skip_with_a_reason_not_a_pass(self):
        self.assertTrue(g47.SLEEP_WAKE_SKIP.startswith('SKIP:'))
        self.assertIn('cannot suspend', g47.SLEEP_WAKE_SKIP)


class Targets(unittest.TestCase):
    def test_the_plain_reboot_is_never_the_windows_host(self):
        windows, peer = device('w', P.WINDOWS), device('p', P.LINUX)
        self.assertIs(g47.plain_host([windows, peer]), peer)
        self.assertIs(g47.plain_host([peer, windows]), peer)

    def test_a_linux_or_macos_cell_reboots_its_first_machine(self):
        first, second = device('a', P.MACOS), device('b', P.LINUX)
        self.assertIs(g47.plain_host([first, second]), first)
        self.assertIs(g47.other([first, second], first), second)

    def test_every_platform_has_a_reboot_command_and_a_boot_id_probe(self):
        self.assertEqual(set(g47.REBOOT), {P.LINUX, P.MACOS})
        self.assertIn('kern.boottime', g47.BOOT_ID)
        self.assertIn('boot_id', g47.BOOT_ID)


class Receipts(unittest.TestCase):
    def test_a_passing_check_is_judged_by_its_status_and_name(self):
        line = '{"check": "exec-ssh-after-restart", "status": "PASS"}'
        self.assertEqual(smoke.judge(0, 'noise\n' + line, 'exec-ssh-after-restart')['status'], 'PASS')

    def test_a_check_that_exits_non_zero_or_reports_fail_is_a_failed_step(self):
        line = '{"check": "exec-ssh-after-restart", "status": "PASS"}'
        with self.assertRaises(V.CheckFailed):
            smoke.judge(1, line, 'exec-ssh-after-restart')
        with self.assertRaises(V.CheckFailed):
            smoke.judge(0, '{"check": "exec-ssh-after-restart", "status": "FAIL"}', 'exec-ssh-after-restart')

    def test_a_receipt_of_another_check_does_not_count(self):
        self.assertIsNone(smoke.receipt('{"check": "tunnel-reboot"}', 'exec-ssh-after-restart'))
        with self.assertRaises(V.CheckFailed):
            smoke.judge(0, '{"check": "tunnel-reboot", "status": "PASS"}', 'exec-ssh-after-restart')

    def test_the_tunnel_outcome_has_no_status_and_still_needs_a_clean_exit(self):
        outcome = '{"check": "tunnel-reboot", "boot_pre": "a", "boot_post": "b", "tunnel_id": "t1"}'
        self.assertEqual(smoke.outcome(0, outcome, 'tunnel-reboot')['tunnel_id'], 't1')
        with self.assertRaises(V.CheckFailed):
            smoke.outcome(1, outcome, 'tunnel-reboot')
        with self.assertRaises(V.CheckFailed):
            smoke.outcome(0, 'RuntimeError: ssh did not come back', 'tunnel-reboot')


if __name__ == '__main__':
    unittest.main()


class RebootHosts(unittest.TestCase):
    def test_only_a_reboot_tagged_host_is_rebooted(self):
        from types import SimpleNamespace
        from e2e.suites.golden import g47_restart_reboot as g47
        azure = SimpleNamespace(host=SimpleNamespace(claimed_as='az-win-1'))
        runner = SimpleNamespace(host=SimpleNamespace(claimed_as='macpool-7'))
        self.assertTrue(g47.survives_reboot(azure, tagged=['az-win-1']))
        self.assertFalse(g47.survives_reboot(runner, tagged=['az-win-1']))
        self.assertFalse(g47.survives_reboot(SimpleNamespace(), tagged=['az-win-1']))

    def test_a_reboot_that_would_strand_the_host_is_setup_fail_naming_it(self):
        from unittest import mock
        from e2e.core import verdict as V
        from e2e.suites.golden import g47_restart_reboot as g47
        t = mock.MagicMock()
        with self.assertRaisesRegex(V.SetupError, 'not covered: the macos reboot'):
            g47.report_not_covered(t, ['the macos reboot (subject-macpool-7 is no reboot host)'])
        g47.report_not_covered(t, [])  # nothing missing: no error
