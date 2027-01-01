"""The UDP block models an office firewall: outbound UDP dropped except DNS and 443, loopback untouched."""
import unittest

import udp_blocked


class Block(unittest.TestCase):
    def test_loopback_is_accepted_before_the_drop(self):
        rule = udp_blocked.BLOCK
        # the local DNS stub answers on lo from port 53 to a random port: dropping it broke every lookup on whole hosts
        self.assertLess(rule.index('oifname "lo" accept'), rule.index('meta l4proto udp drop'))
        self.assertLess(rule.index('udp dport { 53, 443 } accept'), rule.index('meta l4proto udp drop'))
        self.assertIn('hook output', rule)


if __name__ == '__main__':
    unittest.main()
