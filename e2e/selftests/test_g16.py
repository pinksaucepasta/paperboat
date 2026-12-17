"""G-16 pure logic: the Windows ROOT-store judges across a domain change and the macOS lo0/pf readers."""
import types
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import g16_preview as g16

PAPER = 'CN=Paperboat Local Root CA, O=Paperboat Local Development CA, C=US'
FOREIGN = 'CN=Example Root CA, O=Example, C=US'
DEFAULT_TP = 'AA' * 20
NEW_TP = 'BB' * 20
FOREIGN_TP = 'CC' * 20
FOREIGN2_TP = 'DD' * 20


def store(*entries):
    """(thumbprint, subject) pairs as parse_win_roots returns them."""
    return list(entries)


class WinRoots(unittest.TestCase):
    def test_parse_keeps_order_duplicates_and_uppercases(self):
        text = f'{NEW_TP.lower()}\t{PAPER}\n{NEW_TP}\t{PAPER}\n\nno-tab-line\n{FOREIGN_TP}\t{FOREIGN}\n'
        self.assertEqual(g16.parse_win_roots(text),
                         [(NEW_TP, PAPER), (NEW_TP, PAPER), (FOREIGN_TP, FOREIGN)])

    def test_set_happy_one_new_root_default_and_foreign_kept(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        current = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN), (NEW_TP, PAPER))
        self.assertEqual(g16.win_set_store_problems(before, current), [])
        self.assertEqual(g16.win_added_paperboat(before, current), [NEW_TP])

    def test_set_new_root_twice_is_named(self):
        before = store((DEFAULT_TP, PAPER))
        current = store((DEFAULT_TP, PAPER), (NEW_TP, PAPER), (NEW_TP, PAPER))
        self.assertTrue(any('2 times' in p for p in g16.win_set_store_problems(before, current)))

    def test_set_without_new_root_is_named(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        self.assertTrue(any('exactly one new' in p for p in g16.win_set_store_problems(before, before)))

    def test_set_dropping_the_default_root_is_named(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        current = store((FOREIGN_TP, FOREIGN), (NEW_TP, PAPER))
        self.assertTrue(any('left the store' in p for p in g16.win_set_store_problems(before, current)))

    def test_set_touching_foreign_roots_is_named(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        current = store((DEFAULT_TP, PAPER), (NEW_TP, PAPER), (FOREIGN2_TP, FOREIGN))
        self.assertTrue(any('foreign roots changed' in p for p in g16.win_set_store_problems(before, current)))

    def test_reset_happy_test_root_gone_default_as_found(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        current = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        self.assertEqual(g16.win_reset_store_problems(before, current, NEW_TP), [])

    def test_reset_keeping_the_test_root_is_named(self):
        before = store((DEFAULT_TP, PAPER))
        current = store((DEFAULT_TP, PAPER), (NEW_TP, PAPER))
        self.assertTrue(any('still in the LocalMachine ROOT store' in p
                            for p in g16.win_reset_store_problems(before, current, NEW_TP)))

    def test_reset_touching_foreign_roots_is_named(self):
        before = store((DEFAULT_TP, PAPER), (FOREIGN_TP, FOREIGN))
        current = store((DEFAULT_TP, PAPER), (FOREIGN2_TP, FOREIGN))
        self.assertTrue(any('foreign roots changed' in p
                            for p in g16.win_reset_store_problems(before, current, NEW_TP)))

    def test_reset_duplicating_the_default_root_is_named(self):
        before = store((DEFAULT_TP, PAPER))
        current = store((DEFAULT_TP, PAPER), (DEFAULT_TP, PAPER))
        self.assertTrue(any('2 times' in p for p in g16.win_reset_store_problems(before, current, NEW_TP)))

    def test_reset_with_no_root_found_allows_only_the_default_to_appear(self):
        before = store((FOREIGN_TP, FOREIGN))
        current = store((FOREIGN_TP, FOREIGN), (DEFAULT_TP, PAPER))
        self.assertEqual(g16.win_reset_store_problems(before, current, NEW_TP), [])
        current = store((FOREIGN_TP, FOREIGN), (DEFAULT_TP, PAPER), (NEW_TP, PAPER))
        self.assertTrue(g16.win_reset_store_problems(before, current, NEW_TP))


class MacRetire(unittest.TestCase):
    LO0 = ('lo0: flags=8049<UP,LOOPBACK,RUNNING,MULTICAST> mtu 16384\n'
           '\tinet 127.0.0.1 netmask 0xff000000\n'
           '\tinet 127.100.0.1 netmask 0xffffffff\n'
           '\tinet 127.100.0.7 netmask 0xffffffff\n'
           '\tinet6 ::1 prefixlen 128\n')

    def test_parse_lo0_inet_lists_ipv4_only(self):
        self.assertEqual(g16.parse_lo0_inet(self.LO0), ['127.0.0.1', '127.100.0.1', '127.100.0.7'])
        self.assertEqual(g16.parse_lo0_inet(''), [])

    def test_row_declares_the_windows_and_macos_asserts(self):
        asserts = meta.load('G-16').asserts
        self.assertTrue(any('LocalMachine ROOT store exactly once' in a for a in asserts))
        self.assertTrue(any('wildcard listener' in a for a in asserts))
        self.assertTrue(any('pf states are killed' in a for a in asserts))

    def test_scripts_name_the_product_addresses_and_store(self):
        text = g16.WIN_ROOTS_SCRIPT
        self.assertIn('Cert:\\LocalMachine\\Root', text)
        self.assertIn('Thumbprint', text)
        self.assertEqual(g16.GATEWAY_IP, '127.100.0.1')


if __name__ == '__main__':
    unittest.main()


class MacTrustRight(unittest.TestCase):
    """G-16 macos #2/#3 (golden 2026-12-17): a new local access domain's root asks for approval at the Mac's screen,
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
        g16.allow_trust_without_dialog(t, device)
        read, allow = device.commands[0], device.commands[1]
        self.assertIn('authorizationdb read com.apple.trust-settings.admin', read)
        self.assertIn('authorizationdb write com.apple.trust-settings.admin allow', allow)
        self.assertEqual(len(cleanups), 1, 'the restore is registered before the right is weakened')
        cleanups[0]()
        self.assertIn('authorizationdb write com.apple.trust-settings.admin <', device.commands[2])
