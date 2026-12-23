"""The direct checks of a deploy: a check is red only when every round fails it; nodes come from the database; 5xx counts are final."""
import json, unittest
from unittest import mock

import direct_checks

NODE = {"id": "eu.example.test", "role": "relay", "host": "eu.example.test", "tcp_port": 7274, "pin": "sha256//" + "A" * 43 + "="}
CFG = {"sql": "psql-ro", "direct_checks": {"checks": []}}
A, B, OFFLINE = {"api": "HTTP 502"}, {"relay:eu": "refused"}, {"internet": "no answer"}


class Rounds(unittest.TestCase):
    def failures(self, *rounds):
        left, slept = list(rounds), []
        return direct_checks.failures(CFG, run=lambda cfg: left.pop(0), sleep=slept.append), len(left), sum(slept)

    def test_red_only_when_every_round_fails_the_same_check_over_about_a_minute(self):
        self.assertEqual(self.failures({}), ({}, 0, 0))
        self.assertEqual(self.failures(A, {}), ({}, 0, 20))
        self.assertEqual(self.failures(A, B), ({}, 0, 20))  # each passed once
        self.assertEqual(self.failures({**A, **B}, A, A, A), (A, 0, 60))

    def test_a_round_without_internet_judges_nothing_and_no_internet_at_all_is_red(self):
        self.assertEqual(self.failures(OFFLINE, {}), ({}, 0, 20))
        self.assertEqual(self.failures(A, OFFLINE, A, A), (A, 0, 60))
        self.assertEqual(self.failures(*[OFFLINE] * 4), (OFFLINE, 0, 60))


class Nodes(unittest.TestCase):
    def round_of(self, rc, out):
        with mock.patch.object(direct_checks.status_report, "check_only", return_value=[]) as check:
            found = direct_checks.round_of(CFG, query=lambda command, sql: (rc, out))
        return found, check.call_args.args[0]["nodes"]

    def test_the_databases_nodes_are_checked_with_their_key(self):
        self.assertEqual(self.round_of(0, json.dumps([NODE])), ({}, [NODE]))

    def test_no_or_unreadable_nodes_are_red_not_unseen(self):
        for rc, out in ((0, "[]"), (2, "connection refused"), (0, "not json")):
            found, nodes = self.round_of(rc, out)
            self.assertEqual((list(found), nodes), (["nodes"], []))


class ServerErrors(unittest.TestCase):
    def errors(self, *answers):
        left = list(answers)
        return direct_checks.server_errors(CFG, "2026-01-01T00:00:00Z", query=lambda command, sql: left.pop(0), sleep=lambda s: None), len(left)

    def test_a_count_is_final_and_only_a_failed_read_is_retried(self):
        self.assertEqual(self.errors((0, "0\n")), ("", 0))
        self.assertEqual(self.errors((0, "2\n"), (0, "0\n")), ("server 5xx since 2026-01-01T00:00:00Z: 2", 1))
        self.assertEqual(self.errors((255, "ssh: reset"), (0, "0\n")), ("", 0))
        why, _ = self.errors(*[(255, "ssh: reset")] * 4)
        self.assertIn("could not be read: ssh: reset", why)


if __name__ == "__main__":
    unittest.main()
