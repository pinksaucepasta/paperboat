"""check_fleet_deployed.py: every endpoint must report the release's commit.
Run: python3 tools/release/test_check_fleet_deployed.py"""
import io, json, os, sys, unittest
sys.path.insert(0, os.path.dirname(__file__))
import check_fleet_deployed as fleet_check

SHA = "a" * 40
OLD = "b" * 40
FLEET = [
    {"name": "api", "kind": "server", "url": "https://api.example.test"},
    {"name": "console", "kind": "console", "url": "https://app.example.test"},
    {"name": "india-edge", "kind": "edge", "url": "https://edge-in.example.test"},
    {"name": "india-relay", "kind": "relay", "url": "https://relay-in.example.test:7274", "insecure": True},
]


class Response(io.BytesIO):
    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def opener(answers):
    """answers: {url: commit | Exception | raw body}"""
    def open_(request, timeout, context):
        value = answers[request.full_url]
        if isinstance(value, Exception):
            raise value
        if isinstance(value, str) and len(value) == 40:
            body = {"data": {"version": "v", "commit": value}} if request.full_url.endswith("/v1/server-version") else {"commit": value}
            return Response(json.dumps(body).encode())
        return Response(value if isinstance(value, bytes) else json.dumps(value).encode())
    return open_


URLS = {
    "server": "https://api.example.test/v1/server-version",
    "console": "https://app.example.test/api/version",
    "edge": "https://edge-in.example.test/version",
    "relay": "https://relay-in.example.test:7274/version",
}


class FleetCheck(unittest.TestCase):
    def run_check(self, answers, attempts=2):
        slept = []
        code = fleet_check.main(["--release", SHA, "--fleet", json.dumps(FLEET), "--attempts", str(attempts), "--interval", "1"],
                                opener=opener(answers), sleep=slept.append)
        return code, slept

    def test_all_green_passes_in_one_round(self):
        code, slept = self.run_check({u: SHA for u in URLS.values()})
        self.assertEqual((code, slept), (0, []))

    def test_one_old_node_fails_after_every_round_and_is_named(self):
        answers = {u: SHA for u in URLS.values()} | {URLS["relay"]: OLD}
        green, lines = fleet_check.check(FLEET, SHA, opener(answers))
        self.assertFalse(green)
        self.assertEqual([line[:4] for line in lines], ["ok  ", "ok  ", "ok  ", "FAIL"])
        self.assertIn(OLD, lines[3])
        code, slept = self.run_check(answers, attempts=3)
        self.assertEqual((code, len(slept)), (1, 2))

    def test_a_restarting_node_is_retried_and_every_failure_is_reported(self):
        answers = {u: SHA for u in URLS.values()} | {URLS["edge"]: OSError("refused"), URLS["console"]: b"not json"}
        green, lines = fleet_check.check(FLEET, SHA, opener(answers))
        self.assertFalse(green)
        self.assertEqual(sum(line.startswith("FAIL") for line in lines), 2)

    def test_a_node_that_comes_up_in_a_later_round_passes(self):
        import http.client
        rounds = []

        def open_(request, timeout, context):
            if request.full_url == URLS["edge"] and len(rounds) < 1:
                rounds.append(1)
                raise http.client.RemoteDisconnected("restarting")
            return opener({u: SHA for u in URLS.values()})(request, timeout, context)
        slept = []
        code = fleet_check.main(["--release", SHA, "--fleet", json.dumps(FLEET), "--attempts", "3", "--interval", "1"], opener=open_, sleep=slept.append)
        self.assertEqual((code, len(slept)), (0, 1))

    def test_a_commit_that_is_not_40_hex_never_matches(self):
        answers = {u: SHA for u in URLS.values()} | {URLS["server"]: {"data": {"commit": "unknown"}}}
        green, lines = fleet_check.check(FLEET, SHA, opener(answers))
        self.assertFalse(green)
        self.assertIn("no 40-hex commit", lines[0])

    def test_the_fleet_must_name_every_kind_and_only_https_origins(self):
        for bad in (json.dumps(FLEET[:3]), json.dumps([dict(FLEET[0], url="http://api.example.test")] + FLEET[1:]),
                    json.dumps([dict(FLEET[0], url="https://u:p@api.example.test")] + FLEET[1:]),
                    json.dumps([dict(FLEET[0], url="https://api.example.test/x")] + FLEET[1:]),
                    json.dumps(FLEET + [FLEET[0]]), "[]", "nope"):
            with self.assertRaises(SystemExit, msg=bad):
                fleet_check.parse_fleet(bad)
        self.assertEqual(fleet_check.parse_fleet(json.dumps(FLEET)), FLEET)

    def test_release_must_be_a_full_commit(self):
        with self.assertRaises(SystemExit):
            fleet_check.main(["--release", "abc", "--fleet", json.dumps(FLEET)])


if __name__ == "__main__":
    unittest.main()
