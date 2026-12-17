"""G-05's crafted pf.conf derivations and pfctl output readings: pure text logic, no Mac involved."""
import unittest

from e2e.core import meta, platforms as P
from e2e.suites.golden import g05_install_macos as g05

STOCK = ('scrub-anchor "com.apple/*"\n'
         'rdr-anchor "com.apple/*"\n'
         'dummynet-anchor "com.apple/*"\n'
         'anchor "com.apple/*"\n'
         'load anchor com.apple from "/etc/pf.anchors/com.apple"\n')
ANCHOR = 'com.apple/000.paperboat-machineguard'


class CraftedPf(unittest.TestCase):
    def test_skip_lo0_prepends_one_line_and_keeps_the_rest(self):
        crafted = g05.crafted_pf(STOCK, 'skip-lo0')
        self.assertEqual(crafted, 'set skip on lo0\n' + STOCK)

    def test_anchorless_drops_only_the_apple_anchor_line(self):
        crafted = g05.crafted_pf(STOCK, 'anchorless')
        self.assertNotIn('anchor "com.apple/*"', crafted.splitlines())
        self.assertIn('rdr-anchor "com.apple/*"', crafted.splitlines())  # the nat section is untouched
        self.assertEqual(crafted.splitlines(),
                         [line for line in STOCK.splitlines() if line != 'anchor "com.apple/*"'])

    def test_no_rdr_drops_only_the_rdr_anchor_line(self):
        crafted = g05.crafted_pf(STOCK, 'no-rdr')
        self.assertNotIn('rdr-anchor "com.apple/*"', crafted.splitlines())
        self.assertIn('anchor "com.apple/*"', crafted.splitlines())
        self.assertEqual(crafted.splitlines(),
                         [line for line in STOCK.splitlines() if line != 'rdr-anchor "com.apple/*"'])

    def test_the_all_form_of_the_line_is_dropped_too(self):
        with_all = STOCK.replace('anchor "com.apple/*"\n', 'anchor "com.apple/*" all\n')
        self.assertNotIn('anchor "com.apple/*" all', g05.crafted_pf(with_all, 'anchorless').splitlines())

    def test_a_missing_line_to_drop_is_an_error_not_a_noop(self):
        with self.assertRaises(ValueError):
            g05.crafted_pf('pass all\n', 'anchorless')
        with self.assertRaises(ValueError):
            g05.crafted_pf('pass all\n', 'no-rdr')


class PfctlReadings(unittest.TestCase):
    def test_first_filter_anchor_skips_scrub_and_blank_lines(self):
        rules = f'\nscrub-anchor "com.apple/*"\n  anchor   "{ANCHOR}"   all\npass all\n'
        self.assertEqual(g05.first_filter_anchor(rules), f'anchor "{ANCHOR}" all')
        self.assertEqual(g05.first_filter_anchor('scrub-anchor "x"\n'), '')

    def test_guard_anchor_name_from_anchor_children(self):
        self.assertEqual(g05.guard_anchor_name('000.paperboat-machineguard\n100.ApplicationFirewall\n'), ANCHOR)
        self.assertEqual(g05.guard_anchor_name('com.apple/000.paperboat-machineguard\n'), ANCHOR)
        self.assertEqual(g05.guard_anchor_name('100.ApplicationFirewall\n'), '')

    def test_has_rule_matches_the_normalized_line_only(self):
        nat = f'rdr-anchor "com.apple/*"\nrdr-anchor   "{ANCHOR}"   all\n'
        self.assertTrue(g05.has_rule(nat, f'rdr-anchor "{ANCHOR}" all'))
        self.assertFalse(g05.has_rule(nat, f'rdr-anchor "{ANCHOR}"'))


class Registration(unittest.TestCase):
    def test_g05_declares_the_pf_break_and_asserts_the_crafted_cases(self):
        row = meta.collect()['G-05']
        self.assertEqual(row.platforms, (P.MACOS,))
        self.assertIn('pf-not-crafted', row.breaks)
        self.assertIn('service-stopped', row.breaks)
        crafted = [text for text in row.asserts if 'pf.conf' in text]
        self.assertGreaterEqual(len(crafted), 3)
        self.assertGreaterEqual(row.timeout, 1800)


if __name__ == '__main__':
    unittest.main()


class SignInLocation(unittest.TestCase):
    """G-05 macos (golden 2026-12-17): the check looked in $HOME after the sign-in moved into the machine state."""

    def test_the_mode_check_reads_where_pb_keeps_the_sign_in(self):
        import pathlib
        import re
        cli = pathlib.Path(__file__).resolve().parents[2] / 'cli'
        base = re.search(r'func platformBase\(\) string \{ return "([^"]+)" \}',
                         (cli / 'internal/hostruntime/statedir/paths_darwin.go').read_text())[1]
        statedir = (cli / 'internal/hostruntime/statedir/statedir.go').read_text()
        self.assertRegex(statedir, r'func UserDir\(\) string\s+\{ return filepath\.Join\(Base\(\), "user"\) \}')
        self.assertRegex(statedir, r'func ConfigDir\(\) string\s+\{ return filepath\.Join\(UserDir\(\), "config"\) \}')
        self.assertIn('filepath.Join(statedir.ConfigDir(), "credentials")',
                      (cli / 'internal/config/auth.go').read_text())
        self.assertIn(f'd="{base}/user/config/credentials/secrets"', g05.SIGN_IN_MODES)
        self.assertNotIn('$HOME', g05.SIGN_IN_MODES)
