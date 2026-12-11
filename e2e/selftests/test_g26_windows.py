"""G-26's Windows guard-purge steps: the certificate listing parser, the leftovers/purge cert checks, and
the row's registration (asserts and sabotage switch) plus the pure subject/lock-holder invariants the steps
build on. No device: the PowerShell itself is exercised only on a Windows host."""
import unittest

from e2e.core import meta
from e2e.platforms.windows import WindowsDevice, parse_certificates
from e2e.suites.golden import g26_uninstall as g26

OWN = 'CN=Paperboat Local Root CA, O=Paperboat Local Development CA'
SAME_CN = 'CN=Paperboat Local Root CA'
OTHER = 'CN=PBE2E Foreign Root CA abc123, O=PBE2E Foreign CA'


class CertificateListing(unittest.TestCase):
    def test_thumbprint_and_subject_per_line(self):
        text = ('aabbccddeeff00112233445566778899aabbccdd\t' + OWN + '\r\n'
                + '11' * 20 + '\t' + SAME_CN + '\n')
        self.assertEqual(parse_certificates(text),
                         [('AABBCCDDEEFF00112233445566778899AABBCCDD', OWN), ('11' * 20, SAME_CN)])

    def test_anything_else_is_not_a_certificate_line(self):
        for text in ('', '\n', 'not-a-thumbprint\tsubject', 'A' * 39 + '\tsubject',
                     'A' * 41 + '\tsubject', 'A' * 40 + ' subject without a tab', 'A' * 40 + '\t'):
            self.assertEqual(parse_certificates(text), [], repr(text))


class LeftoversAndPurge(unittest.TestCase):
    def test_leftovers_names_a_paperboat_root_left_in_the_store(self):
        self.assertIn(r"Get-ChildItem -LiteralPath 'Cert:\LocalMachine\Root'", WindowsDevice.LEFTOVERS)
        self.assertIn("'*Paperboat Local Root CA*'", WindowsDevice.LEFTOVERS)
        self.assertIn('"trust $($_.Thumbprint) $($_.Subject)"', WindowsDevice.LEFTOVERS)

    def test_purge_removes_the_paperboat_root_from_the_store(self):
        self.assertIn(r"Get-ChildItem -LiteralPath 'Cert:\LocalMachine\Root'", WindowsDevice.PURGE)
        self.assertIn('Remove-Item -LiteralPath ("Cert:', WindowsDevice.PURGE)
        self.assertIn('$_.Thumbprint', WindowsDevice.PURGE)


class OwnRootSubject(unittest.TestCase):
    def test_the_guards_own_subject_is_recognised(self):
        self.assertTrue(g26._own_root_subject(OWN))

    def test_a_foreign_root_with_only_the_same_cn_is_not_own(self):
        self.assertFalse(g26._own_root_subject(SAME_CN))
        self.assertFalse(g26._own_root_subject(OTHER))
        self.assertFalse(g26._own_root_subject(''))


class LockHolder(unittest.TestCase):
    def test_the_holder_takes_the_guards_byte_lock(self):
        # server_windows.go locks one byte at offset 0 of the guard's lock file with LockFileEx.
        self.assertIn('$stream.Lock(0, 1)', g26.GUARD_LOCK_HOLDER)
        self.assertIn('$stream.Unlock(0, 1)', g26.GUARD_LOCK_HOLDER)
        self.assertIn('[IO.FileShare]::ReadWrite', g26.GUARD_LOCK_HOLDER)


class Registration(unittest.TestCase):
    def test_the_row_declares_the_windows_asserts_and_the_cert_break(self):
        test = meta.load('G-26')
        joined = '\n'.join(test.asserts)
        for part in ('removes the Paperboat root it installed and keeps foreign roots', 'Paperboat root CN',
                     'corrupt retained guard root', 'still-running machine guard', 'non-elevated',
                     'sweeps the Paperboat root', 'second pb uninstall after uninstall is a clean no-op'):
            self.assertIn(part, joined)
        self.assertIn('cert-left', test.breaks)
        self.assertIn('binary-left', test.breaks)

    def test_every_windows_step_is_a_module_level_function(self):
        for name in ('windows_trust_fixtures', 'windows_non_elevated_refusal', 'windows_corrupt_root_retained',
                     'windows_guard_lock_refusal', 'windows_trust_after_uninstall',
                     'windows_orphan_sweep_and_second_purge'):
            self.assertTrue(callable(getattr(g26, name, None)), name)


if __name__ == '__main__':
    unittest.main()
