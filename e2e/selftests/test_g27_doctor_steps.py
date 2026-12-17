"""G-27 doctor steps added for the golden map: the Windows PaperboatSshd repair and the macOS approved-trust
install. The pure logic (the sc.exe start-mode mapping that restores the service as found, and the approved-trust
judgement) is tested here; the registration invariants (cleanup registered before the OS state it restores is
changed, sabotage switches declared, steps platform-gated) are checked on the row source."""
import unittest

from e2e.core import config
from e2e.suites.golden import g27_doctor as g27

SOURCE = (config.REPO / 'e2e' / 'suites' / 'golden' / 'g27_doctor.py').read_text(encoding='utf-8')


class ScStartMode(unittest.TestCase):
    def test_every_reported_start_mode_maps_to_its_sc_value(self):
        self.assertEqual(g27.sc_start_mode('Auto'), 'auto')
        self.assertEqual(g27.sc_start_mode('Manual'), 'demand')
        self.assertEqual(g27.sc_start_mode('Disabled'), 'disabled')

    def test_an_unmapped_start_mode_refuses_rather_than_guessing(self):
        with self.assertRaises(KeyError):
            g27.sc_start_mode('Boot')


class ApprovedTrust(unittest.TestCase):
    def test_verified_root_with_its_installed_receipt_is_approved(self):
        self.assertTrue(g27.approved_trust(0, 'installed\n'))

    def test_unverified_root_is_not_approved(self):
        self.assertFalse(g27.approved_trust(1, 'installed\n'))

    def test_verified_root_without_the_receipt_is_not_approved(self):
        self.assertFalse(g27.approved_trust(0, ''))
        self.assertFalse(g27.approved_trust(0, 'pending'))


class Registration(unittest.TestCase):
    def test_the_sshd_restore_is_registered_before_the_service_is_broken(self):
        self.assertLess(SOURCE.index('t.cleanup(restore_sshd'), SOURCE.index('start= disabled'))

    def test_the_trust_right_goes_through_the_one_helper_that_restores_it(self):
        # common.allow_trust_without_dialog registers the restore first (test_g52 and test_g16 prove it)
        self.assertIn('common.allow_trust_without_dialog(t, machine)', SOURCE)
        self.assertNotIn('authorizationdb', SOURCE)

    def test_sabotage_switches_are_declared_and_asked(self):
        for name in ('sshd-repair-skipped', 'trust-not-approved'):
            self.assertIn(f"'{name}':", SOURCE)
            self.assertIn(f"t.broken('{name}')", SOURCE)

    def test_each_new_step_is_platform_gated(self):
        windows = SOURCE.index("if machine.platform == P.WINDOWS:")
        self.assertLess(windows, SOURCE.index("t.step('Windows: pb doctor --repair restores"))
        approved = SOURCE.index('macOS: approving the certificate installs trust')
        self.assertIn("if machine.platform == P.MACOS:", SOURCE[:approved])
        self.assertIn('verify-cert -p ssl', SOURCE)


if __name__ == '__main__':
    unittest.main()
