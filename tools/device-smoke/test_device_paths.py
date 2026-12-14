"""device_paths.py's Linux legs: the host rule shapes, the moved-port count, the stream stall math and the
target selection, plus the smoke rows' registration. No devices: ssh is never reached."""
import hashlib
import unittest
from pathlib import Path
from types import SimpleNamespace

import device_paths as dp


class LinuxRules(unittest.TestCase):
    def setUp(self):
        self.linux = dp.Linux("docker-host", "ct-a", "ct-a")

    def test_the_drop_pair_inserts_and_removes_only_its_rules(self):
        insert, undo = self.linux._drop_pair("-s 10.0.0.2 -d 10.0.0.3")
        self.assertEqual("sudo -n iptables -I DOCKER-USER -s 10.0.0.2 -d 10.0.0.3 -j DROP", insert)
        self.assertIn("sudo -n iptables -D DOCKER-USER -s 10.0.0.2 -d 10.0.0.3 -j DROP 2>/dev/null; true", undo)
        self.assertNotIn(" -F", undo)

    def test_udp_blocked_drops_everything_but_the_allowed_ports_both_ways(self):
        out_rule, in_rule = dp.Linux.udp_rules("10.0.0.2", (53, 443))
        self.assertEqual("-s 10.0.0.2 -p udp ! --dport 53 ! --dport 443", out_rule)
        self.assertEqual("-d 10.0.0.2 -p udp ! --sport 53 ! --sport 443", in_rule)

    def test_cut_addresses_drops_both_directions_on_the_named_ports(self):
        rules = dp.Linux.cut_rules("10.0.0.2", ["203.0.113.7"], ["7274", "1024-7272"], ("UDP",))
        self.assertEqual([
            "-s 10.0.0.2 -d 203.0.113.7 -p udp --dport 7274",
            "-s 203.0.113.7 -d 10.0.0.2 -p udp --sport 7274",
            "-s 10.0.0.2 -d 203.0.113.7 -p udp --dport 1024-7272",
            "-s 203.0.113.7 -d 10.0.0.2 -p udp --sport 1024-7272",
        ], rules)


class MovedCount(unittest.TestCase):
    def test_only_the_targets_flows_in_the_range_count(self):
        text = "\n".join([
            "udp 17 src=10.0.0.2 dst=203.0.113.7 sport=41001 dport=7274",
            "udp 17 src=10.0.0.2 dst=203.0.113.8 sport=41999 dport=7274",
            "udp 17 src=10.0.0.2 dst=203.0.113.9 sport=40000 dport=7274",   # below the range
            "udp 17 src=10.0.0.3 dst=203.0.113.7 sport=41111 dport=7274",   # another machine
            "tcp 6 src=10.0.0.2 dst=203.0.113.7 sport=41002 dport=443",     # counted: the masquerade is UDP-only in the rule, conntrack lines are what they are
        ])
        self.assertEqual(3, dp.moved_count(text, "10.0.0.2", 41000, 41999))
        self.assertEqual(0, dp.moved_count("", "10.0.0.2", 41000, 41999))
        self.assertEqual(0, dp.moved_count(None, "10.0.0.2", 41000, 41999))


class StreamMath(unittest.TestCase):
    def test_the_stall_is_measured_from_the_cut(self):
        cut = 100.0
        self.assertEqual(8.5, dp.worst_stall(cut, [99.0, 103.0, 103.5, 112.0]))  # gaps 3, 0.5, 8.5
        self.assertEqual(3.0, dp.worst_stall(cut, [99.0, 103.0, 103.5]))
        self.assertEqual(float("inf"), dp.worst_stall(cut, [99.0]))
        self.assertEqual(float("inf"), dp.worst_stall(cut, []))

    def test_the_mtu_digest_is_the_repeated_chunk(self):
        chunk = b"0123456789abcdef\n"
        want = hashlib.sha256((chunk * 3)[:40]).hexdigest()
        self.assertEqual(want, dp.mtu_digest(40))
        self.assertEqual(hashlib.sha256(b"").hexdigest(), dp.mtu_digest(0))


class TargetSelection(unittest.TestCase):
    def args(self, **kw):
        base = dict(mac=None, linux=None, windows=False, host="docker-host", peer_ssh=None,
                    name="ct-a", linux_user="pbt", cut_ip=[])
        return SimpleNamespace(**{**base, **kw})

    def test_a_linux_container_on_the_host_is_the_linux_target(self):
        target = dp.target_of(self.args(linux="ct-a"))
        self.assertIsInstance(target, dp.Linux)
        self.assertEqual(("docker-host", "ct-a", "ct-a"), (target.host, target.ct, target.name))

    def test_exactly_one_target_must_be_named(self):
        for kw in ({}, dict(linux="ct-a", mac="macpool-1"), dict(linux="ct-a", windows=True)):
            with self.assertRaisesRegex(SystemExit, "exactly one target"):
                dp.target_of(self.args(**kw))

    def test_a_linux_target_needs_its_host_and_a_container_peer(self):
        with self.assertRaisesRegex(SystemExit, "--host"):
            dp.target_of(self.args(linux="ct-a", host=None))
        with self.assertRaisesRegex(SystemExit, "no --peer-ssh"):
            dp.target_of(self.args(linux="ct-a", peer_ssh="peer-host"))


class Registration(unittest.TestCase):
    def test_the_linux_legs_are_smoke_rows_gated_on_their_fixture(self):
        smoke = Path(__file__).with_name("smoke.sh").read_text()
        self.assertIn("test_device_paths() {", smoke)
        self.assertIn("device-paths-rebind:linux device-paths-relay:linux device-paths-direct:linux", smoke)
        self.assertIn("\ntest_device_paths\n", smoke)
        for setting in ("SMOKE_DEVICE_PATHS_HOST", "SMOKE_DEVICE_PATHS_TARGET", "SMOKE_DEVICE_PATHS_PEER",
                        "SMOKE_DEVICE_PATHS_RELAY"):
            self.assertIn(setting, smoke)


if __name__ == "__main__":
    unittest.main()
