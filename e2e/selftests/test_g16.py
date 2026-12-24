"""G-16 pure logic: the macOS lo0/pf readers and trust right."""
import types
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import common, g16_temporary_tunnel as g16


class MacRetire(unittest.TestCase):
    LO0 = ('lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384\n'
           '\tinet 127.0.0.1 netmask 0xff000000\n'
           '\tinet 127.100.0.1 netmask 0xffffffff\n'
           '\tinet 127.100.0.7 netmask 0xffffffff\n'
           '\tinet6 ::1 prefixlen 128\n')

    def test_parse_lo0_inet_lists_ipv4_only(self):
        self.assertEqual(g16.parse_lo0_inet(self.LO0), ['127.0.0.1', '127.100.0.1', '127.100.0.7'])
        self.assertEqual(g16.parse_lo0_inet(''), [])

    def test_row_declares_the_macos_asserts(self):
        asserts = meta.load('G-16').asserts
        self.assertTrue(any('wildcard listener' in a for a in asserts))
        self.assertTrue(any('pf states are killed' in a for a in asserts))

    def test_scripts_name_the_product_address(self):
        self.assertEqual(g16.GATEWAY_IP, '127.100.0.1')


if __name__ == '__main__':
    unittest.main()


class MacTrustRight(unittest.TestCase):
    """G-16 macos #2/#3 (golden 2026-12-17): this computer's new root asks for approval at the Mac's screen,
    which nobody answers in a run; the cell grants the admin trust right for itself and restores it as found."""

    class Device:
        platform, workdir = P.MACOS, '/tmp/w'

        def __init__(self):
            self.commands, self.files = [], set()

        def path(self, *parts):
            return '/'.join(parts)

        def exists(self, path):
            return path in self.files

        def sh(self, command, timeout=None):
            self.commands.append(command)
            if 'authorizationdb read' in command:
                self.files.add(command.split('> ')[-1].strip("'"))
            return types.SimpleNamespace(ok=lambda: None)

    def test_the_right_is_allowed_for_the_cell_and_restored(self):
        cleanups = []
        t = types.SimpleNamespace(cleanup=lambda fn, what: cleanups.append(fn))
        device = self.Device()
        common.allow_trust_without_dialog(t, device)
        read, allow = device.commands[0], device.commands[1]
        self.assertIn('authorizationdb read com.apple.trust-settings.admin', read)
        self.assertIn('authorizationdb write com.apple.trust-settings.admin allow', allow)
        self.assertEqual(len(cleanups), 1, 'the restore is registered before the right is weakened')
        cleanups[0]()
        self.assertIn('authorizationdb write com.apple.trust-settings.admin <', device.commands[2])
