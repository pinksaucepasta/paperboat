import json, tempfile, unittest
from pathlib import Path

import release_chain as rc

SHA = "a" * 40
V = "2026.12.08.1"


class Fake:
    """gh/git/ssh answers by command fragment; every call is recorded."""

    def __init__(self, ci="success", run_status="completed:success", publish_status="completed:success", fleet_rc=0, draft="true", remote_tag="", head=SHA):
        self.calls, self.ci, self.run_status, self.publish_status = [], ci, run_status, publish_status
        self.fleet_rc, self.draft, self.remote_tag, self.head = fleet_rc, draft, remote_tag, head
        self.dispatch_failures = 0
        self.now = 1_000_000

    def run(self, command, input=None, timeout=300):
        text = " ".join(command)
        self.calls.append(text)
        if "check-runs" in text:
            return 0, self.ci + "\n"
        if "variable get" in text:
            return 0, '[{"name":"api","kind":"server","url":"https://api.example.test"}]'
        if "check_fleet_deployed.py" in text:
            return self.fleet_rc, "fleet log\n"
        if "release view" in text:
            return 0, self.draft + "\n"
        if "ls-remote" in text:
            return 0, (f"{self.remote_tag}\trefs/tags/{V}\n" if self.remote_tag else "")
        if "rev-parse -q --verify" in text:
            return 1, ""
        if "rev-parse origin/main" in text:
            return 0, self.head + "\n"
        if "rev-parse HEAD" in text:
            return 0, self.head + "\n"
        if "repo view" in text:
            return 0, "Org/Repo\n"
        if "run list" in text and "--event push" in text:
            return 0, "111\n"
        if "workflow run" in text and self.dispatch_failures:
            self.dispatch_failures -= 1
            return 1, "HTTP 502"
        if "run list" in text and "workflow_dispatch" in text:
            return 0, ("100\n" if "max // 0" in text else "222\n")
        if "run view 111" in text:
            return 0, self.run_status + "\n"
        if "run view 222" in text:
            return 0, self.publish_status + "\n"
        if "api user" in text:
            return 0, "me\n"
        if "auth token" in text:
            return 0, "tok\n"
        return 0, ""

    def sleep(self, seconds):
        self.now += seconds

    def wall(self):
        return self.now


def chain(fake, deploy, directory, version=V):
    return rc.Chain({"state_dir": directory, "server_host": "root@srv"}, version, directory, deploy, fake.run, lambda *_: None, fake.wall, fake.sleep)


class ReleaseChain(unittest.TestCase):
    def test_a_good_release_runs_every_phase_in_order_and_publishes_last(self):
        fake, deployed = Fake(), []
        with tempfile.TemporaryDirectory() as d:
            code = chain(fake, lambda args: deployed.append(args) or 0, d).go()
            self.assertEqual(code, 0)
            self.assertEqual(deployed[0]["server_image"], f"ghcr.io/org/repo/server:{V}")
            self.assertEqual(deployed[0]["commit"], SHA)
            text = "\n".join(fake.calls)
            order = [text.index(x) for x in ("check-runs", f"tag -a {V}", f"push origin refs/tags/{V}", "run download 111", "docker login", "check_fleet_deployed.py", f"release edit {V}", "workflow run release.yml")]
            self.assertEqual(order, sorted(order))
            self.assertIn(f"release_tag={V}", text)
            self.assertIn("qualification_run=111", text)
            self.assertTrue(all(v == "ok" for v in json.loads((Path(d) / f"release-{V}.json").read_text())["phases"].values()))

    def test_red_ci_refuses_before_anything_changes(self):
        fake, deployed = Fake(ci="failure"), []
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: deployed.append(a) or 0, d).go(), 3)
        self.assertEqual(deployed, [])
        self.assertFalse(any("tag -a" in c or "push" in c for c in fake.calls))

    def test_a_fleet_that_does_not_report_the_release_publishes_nothing(self):
        fake = Fake(fleet_rc=1)
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: 0, d).go(), 1)
        self.assertFalse(any("release edit" in c or "workflow run" in c for c in fake.calls))

    def test_an_already_public_release_is_not_edited_again(self):
        fake = Fake(draft="false")
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: 0, d).go(), 0)
        self.assertFalse(any("release edit" in c for c in fake.calls))
        self.assertTrue(any("workflow run" in c for c in fake.calls))

    def test_a_red_tag_run_stops_before_the_deploy(self):
        fake, deployed = Fake(run_status="completed:failure"), []
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: deployed.append(a) or 0, d).go(), 1)
        self.assertEqual(deployed, [])

    def test_a_red_deploy_publishes_nothing_and_returns_its_code(self):
        fake = Fake()
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: 1, d).go(), 1)
            self.assertEqual(chain(Fake(), lambda a: 2, tempfile.mkdtemp()).go(), 2)
        self.assertFalse(any("workflow run" in c for c in fake.calls))
        self.assertTrue(any("docker logout" in c for c in fake.calls))  # the registry login never outlives the deploy

    def test_a_rerun_resumes_after_a_red_publish_without_deploying_again(self):
        deployed = []
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(Fake(publish_status="completed:failure"), lambda a: deployed.append(a) or 0, d).go(), 1)
            fake = Fake()
            self.assertEqual(chain(fake, lambda a: deployed.append(a) or 0, d).go(), 0)
        self.assertEqual(len(deployed), 1)
        self.assertEqual(sum("workflow run" in c for c in fake.calls), 1)
        self.assertFalse(any("tag -a" in c or "check-runs" in c for c in fake.calls))

    def test_a_tag_that_exists_elsewhere_is_refused_and_main_moving_restarts_the_checks(self):
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(Fake(remote_tag="b" * 40), lambda a: 0, d).go(), 3)
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(Fake(ci="failure"), lambda a: 0, d).go(), 3)
            fake = Fake(head="c" * 40)
            c = chain(fake, lambda a: 0, d)
            c.go()
            self.assertEqual(c.state["sha"], "c" * 40)

    def test_a_failed_dispatch_is_not_recorded_and_the_rerun_dispatches_again(self):
        fake = Fake()
        fake.dispatch_failures = 1
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(chain(fake, lambda a: 0, d).go(), 1)
            self.assertEqual(chain(fake, lambda a: 0, d).go(), 0)
        self.assertEqual(sum(c.startswith("gh workflow run") for c in fake.calls), 2)

    def test_the_publish_run_is_the_first_dispatch_run_after_the_one_seen_before_dispatching(self):
        fake = Fake()
        with tempfile.TemporaryDirectory() as d:
            c = chain(fake, lambda a: 0, d)
            self.assertEqual(c.go(), 0)
            self.assertEqual(c.state["publish_after"], 100)
            self.assertEqual(c.state["publish_run"], "222")
        self.assertTrue(any("databaseId > 100" in x for x in fake.calls))

    def test_versions_must_be_release_versions(self):
        for bad in ("2026.12.8.1", "v1", "2026.12.08", "2026.12.08.01"):
            with self.assertRaises(rc.Refused):
                rc.Chain({}, bad, ".", lambda a: 0)


if __name__ == "__main__":
    unittest.main()
