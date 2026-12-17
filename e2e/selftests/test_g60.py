"""G-60 (DNS down, kept address): registration and the port-53 drop script's shape."""
import unittest

from e2e.core import meta, platforms as P, plan
from e2e.suites.golden import g60_dns_kept as g60


class MetaAndPlan(unittest.TestCase):
    def test_row_is_registered_and_classified(self):
        test = meta.load('G-60')
        self.assertEqual(test.id, 'G-60')
        self.assertEqual(tuple(test.platforms), (P.LINUX,))
        self.assertEqual(test.needs, ('account', 'devices:2'))
        self.assertEqual(plan.kind('G-60'), plan.OWN)
        self.assertEqual(plan.placement(['G-60'], P.LINUX), 'systemd', 'its firewall rules run in a privileged box (measured 2026-12-17)')
        self.assertIn('kept-address-blocked', test.breaks)


class DnsDropScript(unittest.TestCase):
    def test_rules_drop_port_53_both_ways_and_nothing_else(self):
        self.assertIn('nft delete table inet pbe2e_g60dns', g60._removal())
        self.assertIn('udp dport 53 drop', g60.RULES)
        self.assertIn('tcp sport 53 drop', g60.RULES)
        self.assertIn('policy accept', g60.RULES)


if __name__ == '__main__':
    unittest.main()
