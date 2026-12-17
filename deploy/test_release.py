import hashlib, json, os, tempfile, threading, unittest
from types import SimpleNamespace

import release

COMMIT = "c" * 40
SERVING = "b" * 40
PB_DIR = tempfile.mkdtemp()
PB_SHA = {}
for arch in ("amd64", "arm64"):
    with open(os.path.join(PB_DIR, f"pb-linux-{arch}"), "wb") as f:
        f.write(arch.encode())
    PB_SHA[arch] = hashlib.sha256(arch.encode()).hexdigest()


class Fake:
    """Hosts that answer each command; `red` names the first command fragment that fails."""

    def __init__(self, red="", code=1):
        self.calls, self.red, self.code, self.now = [], red, code, 1_000_000
        self.server_env, self.stdins, self.backup_age = "", [], 3600
        self.serving = "paperboat-server:old"
        # pbh's upgrade waits for one round of checks (so they run beside it); held: it also waits for --abort
        self.checked, self.aborted, self.held = threading.Event(), threading.Event(), False

    def sh(self, host, script, stdin=None, timeout=None):
        self.calls.append((host, script))
        if stdin is not None:
            self.stdins.append((host, script, stdin))
        if "test -e" in script and "sentry-dsn" in script:
            return 0, self.server_env
        if "support_report_groups" in script:
            self.checked.set()
        if "update --abort" in script:
            self.aborted.set()
        if "update --server-image" in script:
            self.checked.wait(5)
            if self.held:
                self.aborted.wait(5)
                return 1, "Upgrade failed, the previous server serves on: stopped by pbh update --abort"
        if self.red and self.red in script:
            return self.code, "boom"
        if "update --server-image" in script:
            return 0, "Restore point (UTC, before the first migration): 2026-12-15T10:00:00Z\nUpgrade done: the new server serves every request.\n"
        if "server/slot" in script:
            return 0, self.serving + "\n"
        if "uname -m" in script:
            return 0, ("x86_64" if host == "local" else "aarch64") + "\n"
        if "sha256sum /home/pbt/pb" in script:
            return 0, f"{PB_SHA['amd64' if script.endswith('amd64') else 'arm64']}  /home/pbt/pb\n"
        if "pb version --json" in script:
            return 0, json.dumps({"ok": True, "data": {"version": "2026.12.05.3", "commit": COMMIT}}) + "\n"
        if "support_report_groups" in script:
            return 0, "0\n"
        if "pgbr" in script and "info --output=json" in script:
            return 0, json.dumps([{"name": "paperboat", "status": {"code": 0, "message": "ok"},
                                   "backup": [{"timestamp": {"start": self.now - 7200, "stop": self.now - self.backup_age}}]}])
        if "image.revision" in script:
            return 0, (COMMIT if any(new in script for new in ("relay:new", "edge:new", "srv:new")) else SERVING) + "\n"
        if "docker ps --filter" in script:
            return 0, "paperboat-pbh-relay relay:old\npaperboat-pbh-edge edge:old\n"
        return 0, ""

    def local(self, script, stdin=None):
        return self.sh("local", script if stdin is None else f"{script} <<< {stdin}")

    def wall(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


CFG = {"server_host": "srv", "directory": "/opt/paperboat", "database_host": "db", "pgbackrest": "pgbr", "api_host": "api.example.test",
       "sql": "psql-ro", "console": "PB_CONSOLE_COMMIT={commit} console-prod.sh",
       "upgrade_hold_seconds": 120, "upgrade_steps": "5,50", "region_seconds": 60, "interval": 0.01,
       "vantages": [{"name": n, "host": f"v-{n}", "check": f"check-{n}"} for n in ("india", "eu", "us")],
       "canary_machines": [{"host": "local", "container": "pb-canary-a"}, {"host": "c-host", "container": "pb-canary-b"}],
       "regions": [{"name": n, "host": f"edge-{n}", "vantage": n} for n in ("india", "eu", "us")]}


def run(fake, **cfg):
    out = []
    with tempfile.TemporaryDirectory() as d:
        r = release.Release({**CFG, "state_dir": d, **cfg},
                            SimpleNamespace(commit=COMMIT, server_image="srv:new", relay_image="relay:new", edge_image="edge:new", pb_dir=PB_DIR),
                            fake.sh, fake.local, wall=fake.wall, sleep=fake.sleep, say=out.append, require_main=lambda c: None)
        code = r.run()
        return code, r.state, "\n".join(out)


def index(fake, fragment, start=0):
    return next(i for i, (_, s) in enumerate(fake.calls) if i >= start and fragment in s)


class ReleaseTest(unittest.TestCase):
    def test_a_good_release_runs_every_step_in_order(self):
        fake = Fake()
        code, state, _ = run(fake)
        self.assertEqual(code, 0)
        self.assertEqual(list(state["steps"]), list(release.STEPS))
        order = [index(fake, f) for f in ("pgbr check", "pgbr --log-level-console=error info --output=json", "migration_check.py", "./pb install",
                                          "docker pull -q srv:new", "update --server-image srv:new", "install --relay-image relay:new",
                                          "console-prod.sh")]
        self.assertEqual(order, sorted(order))
        upgrade = fake.calls[index(fake, "update --server-image")]
        self.assertEqual(upgrade, ("srv", "sudo -n /usr/local/lib/paperboat-selfhost/pbh update --server-image srv:new --hold 120s --steps 5,50"))
        self.assertEqual(state["restore_point"], "2026-12-15T10:00:00Z")
        self.assertIn(f"migration_check.py {SERVING} {COMMIT}", fake.calls[index(fake, "migration_check.py")][1])
        self.assertTrue(any("support_report_groups" in s for _, s in fake.calls))
        hosts = [h for h, s in fake.calls if "install --relay-image relay:new" in s]
        self.assertEqual(hosts, ["edge-india", "edge-eu", "edge-us"])
        # after India's install only the EU and US vantages judge it
        first = index(fake, "install --relay-image relay:new")
        self.assertEqual({h for h, s in fake.calls[first:index(fake, "install --relay-image relay:new", first + 1)] if h.startswith("v-")},
                         {"v-eu", "v-us"})
        self.assertNotIn("update --abort", " ".join(s for _, s in fake.calls))
        self.assertIn("rm -f /opt/paperboat/deploy.lock", fake.calls[-1][1])

    def test_one_probe_device_outside_every_region_judges_each_region_after_its_install(self):
        fake = Fake()
        code, _, _ = run(fake, vantages=[{"name": "device", "host": "v-device", "check": "check-device"}],
                         regions=[{"name": n, "host": f"edge-{n}"} for n in ("india", "eu", "us")])
        self.assertEqual(code, 0)
        installs = [i for i, (_, s) in enumerate(fake.calls) if "install --relay-image relay:new" in s]
        self.assertEqual(len(installs), 3)
        for first, nxt in zip(installs, installs[1:] + [len(fake.calls)]):
            self.assertEqual({h for h, s in fake.calls[first:nxt] if h.startswith("v-")}, {"v-device"})

    def rerun(self, fake, steps, regions=None, **extra):
        """A second run on the state an earlier one left: steps are {step: result}, regions {name: {"done": True}}."""
        with tempfile.TemporaryDirectory() as d:
            state = {"commit": COMMIT, "steps": steps, **extra}
            if regions:
                state["regions"] = regions
            (release.Path(d) / f"{COMMIT}.json").write_text(json.dumps(state))
            out = []
            r = release.Release({**CFG, "state_dir": d}, SimpleNamespace(commit=COMMIT, server_image="srv:new", relay_image="relay:new",
                                                                         edge_image="edge:new", pb_dir=PB_DIR),
                                fake.sh, fake.local, wall=fake.wall, sleep=fake.sleep, say=out.append, require_main=lambda c: None)
            return r.run(), "\n".join(out)

    def test_a_stale_or_unhealthy_backup_is_red_before_anything_changes(self):
        fake = Fake()
        fake.backup_age = release.BACKUP_MAX_AGE + 1
        code, state, said = run(fake)
        self.assertEqual((code, list(state["steps"])), (1, ["backup"]))
        self.assertIn("the newest backup ended", said)
        self.assertFalse(any("migration_check.py" in s for _, s in fake.calls))
        now = 1_000_000
        self.assertIn("no good backup", release.stale_backup('[{"status": {"code": 0}, "backup": []}]', now))
        self.assertIn("no good backup", release.stale_backup("ERROR: [055]: unable to load info file", now))
        errored = '[{"status": {"code": 0}, "backup": [{"error": true, "timestamp": {"stop": 999999}}]}]'
        self.assertIn("no good backup", release.stale_backup(errored, now))
        self.assertEqual(release.stale_backup('WARN: noise\n[{"status": {"code": 0}, "backup": [{"timestamp": {"stop": 999999}}]}]', now), "")
        self.assertEqual(release.stale_backup('[{"status": {"code": 3, "message": "missing stanza data"}, "backup": []}]', now),
                         "stanza status: missing stanza data")
        bad = '[{"status": {"code": 2, "message": "no valid backups"}, "backup": [{"timestamp": {"stop": 999999}}]}]'
        self.assertEqual(release.stale_backup(bad, now), "stanza status: no valid backups")
        self.assertEqual(release.stale_backup(bad.replace('"code": 2', '"code": 0'), now), "")

    def test_a_rerun_after_the_promote_resumes_at_the_regions_that_are_not_done(self):
        fake = Fake()
        ok = {s: "ok" for s in release.STEPS[: release.STEPS.index("server") + 1]}
        code, out = self.rerun(fake, {**ok, "regions": "red: eu"}, {"india": {"done": True}})
        self.assertEqual(code, 0)
        text = "\n".join(s for _, s in fake.calls)
        for skipped in ("pgbr check", "update --server-image", "./pb install"):
            self.assertNotIn(skipped, text)
        self.assertEqual([h for h, s in fake.calls if "install --relay-image relay:new" in s], ["edge-eu", "edge-us"])
        self.assertIn("console-prod.sh", text)
        self.assertIn("india: already on this release", out)

    def test_a_rerun_after_a_red_before_the_promote_runs_every_step_again(self):
        fake = Fake()
        code, _ = self.rerun(fake, {"backup": "ok", "migrations": "ok", "clients": "ok", "server": "red: x; rolled back"})
        self.assertEqual(code, 0)
        self.assertTrue(any("pgbr check" in s for _, s in fake.calls))
        self.assertTrue(any("update --server-image" in s for _, s in fake.calls))

    def test_a_rerun_after_a_failed_post_deploy_migration_is_refused(self):
        fake = Fake()
        code, out = self.rerun(fake, {"backup": "ok", "server": "stopped: the new server serves, but the upgrade failed"})
        self.assertEqual(code, 2)
        self.assertIn("act by hand", out)
        self.assertEqual(fake.calls, [])  # nothing touched, not even the deploy lock

    def test_a_state_of_another_commit_is_not_resumed(self):
        fake = Fake()
        with tempfile.TemporaryDirectory() as d:
            (release.Path(d) / f"{COMMIT}.json").write_text(json.dumps({"commit": "f" * 40, "steps": {"server": "ok"}}))
            r = release.Release({**CFG, "state_dir": d}, SimpleNamespace(commit=COMMIT, server_image="srv:new", relay_image="relay:new",
                                                                         edge_image="edge:new", pb_dir=PB_DIR),
                                fake.sh, fake.local, wall=fake.wall, sleep=fake.sleep, say=lambda *_: None, require_main=lambda c: None)
            self.assertEqual(r.state["steps"], {})

    def test_each_red_step_rolls_back_that_step_and_stops(self):
        cases = {
            "pgbr check": ("backup", False), "migration_check.py": ("migrations", False), "./pb install": ("clients", False),
            "update --server-image": ("server", True), "install --relay-image relay:new": ("regions", False),
            "console-prod.sh": ("console", False),
        }
        for fragment, (step, upgraded) in cases.items():
            with self.subTest(step=step):
                fake = Fake(red=fragment)
                code, state, said = run(fake)
                self.assertEqual(code, 1)
                self.assertEqual(list(state["steps"])[-1], step)
                self.assertTrue(state["steps"][step].endswith("rolled back"), state["steps"][step])
                self.assertEqual(any("update --abort" in s for _, s in fake.calls), upgraded)
                later = release.STEPS[release.STEPS.index(step) + 1:]
                self.assertFalse(set(later) & set(state["steps"]))
                self.assertEqual("paperboat-backup restore" in said, upgraded)

    def test_a_red_region_is_rolled_back_and_later_regions_are_untouched(self):
        fake = Fake()
        r_calls = []

        def sh(host, script, stdin=None, timeout=None):
            r_calls.append((host, script))
            if host == "v-us" and any("install --relay-image relay:new" in s and h == "edge-india" for h, s in r_calls):
                return 1, "us down"
            return original(host, script, stdin, timeout)
        original, fake.sh = fake.sh, sh
        code, state, said = run(fake)
        self.assertEqual(code, 1)
        self.assertEqual(list(state["steps"])[-1], "regions")
        installs = [(h, s) for h, s in r_calls if "pbh install" in s]
        self.assertEqual([h for h, _ in installs], ["edge-india", "edge-india"])
        self.assertIn("--relay-image relay:old --edge-image edge:old", installs[1][1])
        self.assertNotIn("eu", state["regions"])

    def test_a_new_node_that_reaches_the_probes_late_settles_before_the_hold(self):
        fake = Fake()
        r_calls, late = [], {"left": 2}

        def sh(host, script, stdin=None, timeout=None):
            r_calls.append((host, script))
            if host == "v-us" and late["left"] and any("install --relay-image relay:new" in s and h == "edge-india" for h, s in r_calls):
                late["left"] -= 1  # the first two rounds after India's install: its relay is not in the set yet
                return 1, "relay set names no key"
            return original(host, script, stdin, timeout)
        original, fake.sh = fake.sh, sh
        code, state, said = run(fake)
        self.assertEqual(code, 0, said)
        self.assertEqual(late["left"], 0)
        self.assertFalse(any("relay:old" in s for _, s in r_calls))

    def test_canary_clients_get_the_release_pb_before_the_switch(self):
        fake = Fake()
        code, state, _ = run(fake)
        self.assertEqual(code, 0)
        installs = [(h, s) for h, s in fake.calls if "./pb install" in s]
        self.assertEqual([h for h, _ in installs], ["local", "c-host"])
        self.assertTrue(all("-u pbt" in s and "pb-canary" in s for _, s in installs))
        copy = [s for h, s in fake.calls if "cat >/home/pbt/pb.new" in s]
        self.assertTrue(copy[0].endswith("pb-linux-amd64") and not copy[0].startswith("ssh"))
        self.assertTrue(copy[1].startswith("ssh -o BatchMode=yes c-host ") and copy[1].endswith("pb-linux-arm64"))
        self.assertLess(index(fake, "pb version --json"), index(fake, "update --server-image srv:new"))
        self.assertEqual(state["clients"]["sha256"], PB_SHA)
        self.assertEqual(set(state["clients"]["machines"].values()), {"2026.12.05.3"})

    def test_a_canary_left_on_another_build_is_red_and_every_machine_is_tried(self):
        fake = Fake()
        original = fake.sh

        def sh(host, script, stdin=None):
            if "pb version --json" in script and host == "local":
                return 0, json.dumps({"data": {"version": "2026.12.02.1", "commit": SERVING}})
            if "./pb install" in script and host == "c-host":
                return 1, "tuf: invalid metadata"
            return original(host, script, stdin)
        fake.sh = sh
        code, state, said = run(fake)
        self.assertEqual(code, 1)
        self.assertTrue(state["steps"]["clients"].endswith("rolled back"))
        self.assertIn("2026.12.02.1", said)
        self.assertIn("tuf: invalid metadata", said)
        self.assertFalse(any("update --server-image srv:new" in s for _, s in fake.calls))

    def test_an_unknown_canary_arch_is_red_before_any_copy(self):
        fake = Fake()
        original = fake.sh
        fake.sh = lambda h, s, stdin=None: (0, "riscv64\n") if "uname -m" in s and h == "c-host" else original(h, s, stdin)
        code, state, said = run(fake)
        self.assertEqual(code, 1)
        self.assertIn("no release pb for arch riscv64", said)
        self.assertEqual([h for h, s in fake.calls if "./pb install" in s], ["local"])
        self.assertFalse(any("update --server-image srv:new" in s for _, s in fake.calls))

    def test_a_wrong_digest_after_the_copy_is_red_and_names_upgraded_machines(self):
        fake = Fake()
        original = fake.sh
        fake.sh = lambda h, s, stdin=None: (0, "0" * 64) if "sha256sum" in s and h == "local" and "c-host" in s else original(h, s, stdin)
        code, state, said = run(fake)
        self.assertEqual(code, 1)
        self.assertIn("c-host pb-canary-b: copying pb", said)
        self.assertIn("already on the new pb (reinstall the old one by hand): local pb-canary-a", said)

    def test_a_missing_pb_or_canary_list_refuses_before_any_change(self):
        for cfg, pb_dir in (({"canary_machines": None}, PB_DIR), ({}, tempfile.mkdtemp())):
            fake = Fake()
            out = []
            with tempfile.TemporaryDirectory() as d:
                c = {**CFG, "state_dir": d, **cfg}
                if c.get("canary_machines") is None:
                    c.pop("canary_machines")
                r = release.Release(c, SimpleNamespace(commit=COMMIT, server_image="srv:new", relay_image="relay:new",
                                    edge_image="edge:new", pb_dir=pb_dir), fake.sh, fake.local, wall=fake.wall,
                                    sleep=fake.sleep, say=out.append, require_main=lambda c: None)
                self.assertEqual(r.run(), 3)
            self.assertIn("refused", out[-1])
            self.assertFalse(any("noclobber" in s for _, s in fake.calls))

    def test_a_red_check_during_the_upgrade_stops_pbh_and_is_rolled_back(self):
        fake = Fake(red="check-eu")
        fake.held = True
        code, state, said = run(fake)
        self.assertEqual((code, list(state["steps"])[-1]), (1, "server"))
        self.assertTrue(state["steps"]["server"].endswith("rolled back"), state["steps"]["server"])
        self.assertLess(index(fake, "update --server-image"), index(fake, "update --abort"))
        self.assertIn("eu: boom", state["steps"]["server"])
        self.assertIn("paperboat-backup restore", said)

    def test_an_upgrade_that_fails_after_the_switch_stops_without_rollback(self):
        fake = Fake(red="update --server-image")
        fake.serving = "srv:new"  # pbh's promote moved the serving image before it failed
        code, state, said = run(fake)
        self.assertEqual(code, 2)
        self.assertTrue(state["steps"]["server"].startswith("stopped"))
        self.assertFalse(any("update --abort" in s for _, s in fake.calls))
        self.assertNotIn("point-in-time restore", said)

    def test_pbh_exit_4_means_the_new_server_serves_and_stops_without_rollback(self):
        fake = Fake(red="update --server-image", code=4)  # the serving container may still show the old image
        code, state, said = run(fake)
        self.assertEqual(code, 2)
        self.assertTrue(state["steps"]["server"].startswith("stopped"))
        self.assertFalse(any("update --abort" in s for _, s in fake.calls))

    def test_an_interrupt_during_the_upgrade_stops_pbh(self):
        fake = Fake()
        fake.held = True
        original = fake.sh

        def sh(host, script, stdin=None, timeout=None):
            if "support_report_groups" in script:
                fake.checked.set()
                raise KeyboardInterrupt
            return original(host, script, stdin, timeout)
        fake.sh = sh
        with self.assertRaises(KeyboardInterrupt):
            run(fake)
        self.assertTrue(any("update --abort" in s for _, s in fake.calls))

    def test_a_region_image_from_another_commit_is_refused_before_install(self):
        fake = Fake()
        out = []
        with tempfile.TemporaryDirectory() as d:
            r = release.Release({**CFG, "state_dir": d}, SimpleNamespace(commit=COMMIT, server_image="srv:new",
                                relay_image="relay:stale", edge_image="edge:new", pb_dir=PB_DIR), fake.sh, fake.local, wall=fake.wall,
                                sleep=fake.sleep, say=out.append, require_main=lambda c: None)
            self.assertEqual(r.run(), 1)
        self.assertEqual(list(r.state["steps"])[-1], "regions")
        self.assertFalse(any("install --relay-image" in s for _, s in fake.calls))
        india = [s for h, s in fake.calls if h == "edge-india"]
        self.assertEqual(india[1:3], ["sudo -n docker pull -q relay:stale",
                         "sudo -n docker image inspect --format '{{index .Config.Labels \"org.opencontainers.image.revision\"}}' relay:stale"])

    def test_the_server_step_pulls_and_checks_the_image_first_and_a_failure_is_red(self):
        fake = Fake()
        run(fake)
        i = index(fake, "docker pull -q srv:new")
        self.assertEqual(fake.calls[i], ("srv", "sudo -n docker image inspect srv:new >/dev/null 2>&1 || sudo -n docker pull -q srv:new"))
        self.assertLess(i, index(fake, "update --server-image"))
        for red in ("docker pull -q srv:new", "revision\"}}' srv:new"):
            fake = Fake(red=red)
            code, state, said = run(fake)
            self.assertEqual((code, list(state["steps"])[-1]), (1, "server"), red)
            self.assertFalse(any("update --server-image" in s for _, s in fake.calls))
            self.assertNotIn("restore", said)  # red before anything was migrated

    def test_a_held_lock_changes_nothing(self):
        fake = Fake(red="noclobber")
        code, state, said = run(fake)
        self.assertEqual(code, 3)
        self.assertEqual(state["steps"], {})
        self.assertFalse(any("pgbr" in s for _, s in fake.calls))


DSN = "https://0123abcdef@o1.ingest.example.test/42"


class Sentry(unittest.TestCase):
    def test_each_node_gets_the_server_dsn_on_stdin_before_pbh_install(self):
        fake = Fake()
        fake.server_env = "sudo: noise on stderr\n" + DSN + "\n"
        code, state, said = run(fake)
        self.assertEqual(code, 0, said)
        for n in ("india", "eu", "us"):
            write = next(i for i, (h, s) in enumerate(fake.calls) if h == f"edge-{n}" and "sentry-dsn" in s)
            self.assertLess(write, index(fake, "pbh install", write))
            self.assertIn("echo production >", fake.calls[write][1])
        self.assertEqual([(h, i) for h, _, i in fake.stdins], [(f"edge-{n}", DSN + "\n") for n in ("india", "eu", "us")])
        self.assertFalse(any(DSN in s for _, s in fake.calls))
        self.assertNotIn(DSN, said)
        self.assertNotIn("0123abcdef", json.dumps(state))
        self.assertEqual(sum("test -e" in s and "sentry-dsn" in s for _, s in fake.calls), 1)

    def test_a_canary_region_is_labelled_canary(self):
        fake = Fake()
        fake.server_env = DSN + "\n"
        regions = [{**r, "sentry_environment": "canary"} if r["name"] == "eu" else r for r in CFG["regions"]]
        code, _, said = run(fake, regions=regions)
        self.assertEqual(code, 0, said)
        writes = {h: s for h, s, _ in fake.stdins}
        self.assertIn("echo canary >", writes["edge-eu"])
        self.assertIn("echo production >", writes["edge-india"])

    def test_no_dsn_warns_and_the_release_goes_on(self):
        for env in ("", "not a dsn https://x\n", "disabled\n"):
            fake = Fake()
            fake.server_env = env
            code, _, said = run(fake)
            self.assertEqual(code, 0, said)
            self.assertIn("WARNING", said)
            self.assertEqual(fake.stdins, [])
            self.assertEqual(sum("pbh install" in s for _, s in fake.calls), 3)

    def test_a_failed_write_warns_and_the_release_goes_on(self):
        fake = Fake(red="sentry-dsn")
        fake.server_env = DSN + "\n"
        code, _, said = run(fake)
        self.assertEqual(code, 0, said)
        self.assertIn("writing the Sentry DSN failed", said)
        self.assertNotIn(DSN, said)

    def test_a_staging_stand_in_gets_no_dsn(self):
        fake = Fake()
        fake.server_env = DSN + "\n"
        regions = [{**r, "install": "stand-in {relay} {edge}"} for r in CFG["regions"]]
        code, _, said = run(fake, regions=regions)
        self.assertEqual(code, 0, said)
        self.assertEqual(fake.stdins, [])


class SentryShell(unittest.TestCase):
    """The real node write and server read scripts, run locally: /var/lib -> a temp dir, sudo stubbed out."""

    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.state = os.path.join(self.root, "paperboat-selfhost")
        os.mkdir(self.state)
        self.dsn = os.path.join(self.state, "sentry-dsn")
        with open(self.dsn, "w") as f:
            f.write("https://old@o.example.test/1\n")

    def write(self, stdin, env="production"):
        script = release.WRITE_NODE_SENTRY.replace("{env}", env).replace("/var/lib", self.root).replace("sudo -n ", "")
        return release.shell("local", script, stdin=stdin)

    def read(self, d):
        return release.shell("local", release.READ_SERVER_DSN.replace("{d}", d).replace("sudo -n ", ""))

    def test_a_good_dsn_replaces_the_old_one(self):
        rc, out = self.write(DSN + "\n", "canary")
        self.assertEqual(rc, 0, out)
        self.assertEqual(open(self.dsn).read(), DSN + "\n")
        self.assertEqual(open(os.path.join(self.state, "sentry-environment")).read(), "canary\n")
        self.assertEqual(oct(os.stat(self.dsn).st_mode & 0o777), "0o600")
        self.assertEqual([n for n in os.listdir(self.root) if n.startswith(".pb-")], [])

    def test_symlinks_at_the_destination_and_old_temp_names_are_not_followed(self):
        victim = os.path.join(self.root, "victim")
        with open(victim, "w") as f:
            f.write("keep\n")
        os.remove(self.dsn)
        for name in ("sentry-dsn", "sentry-environment", ".sentry-dsn.tmp", ".sentry-environment.tmp"):
            os.symlink(victim, os.path.join(self.state, name))
        rc, out = self.write(DSN + "\n")
        self.assertEqual(rc, 0, out)
        self.assertEqual(open(victim).read(), "keep\n")
        self.assertFalse(os.path.islink(self.dsn))
        self.assertEqual(open(self.dsn).read(), DSN + "\n")

    def test_empty_cut_or_bad_stdin_keeps_the_old_dsn(self):
        for stdin in ("", DSN, DSN[:20] + "\n", "not a dsn\n", DSN + "\n" + DSN + "\n"):
            rc, _ = self.write(stdin)
            self.assertNotEqual(rc, 0, repr(stdin))
            self.assertEqual(open(self.dsn).read(), "https://old@o.example.test/1\n")
            self.assertEqual([n for n in os.listdir(self.root) if n.startswith(".pb-")], [])

    def test_the_server_read_follows_pbhs_dsn_file(self):
        d = tempfile.mkdtemp()
        rc, out = self.read(d)
        self.assertEqual((rc, out.strip()), (0, "disabled"))
        os.makedirs(os.path.join(d, "server", "secrets"))
        with open(os.path.join(d, "server", "secrets", "sentry-dsn"), "w") as f:
            f.write(DSN + "\n")
        rc, out = self.read(d)
        self.assertEqual((rc, out.strip()), (0, DSN))

    def test_an_unreadable_dsn_is_not_zero(self):
        d = tempfile.mkdtemp()
        os.makedirs(os.path.join(d, "server", "secrets", "sentry-dsn"))
        rc, _ = self.read(d)
        self.assertNotEqual(rc, 0)


class Install(unittest.TestCase):
    def test_pbh_by_default_and_a_configured_command_otherwise(self):
        self.assertEqual(release.install({}, "r:1", "e:1"),
                         "sudo -n /usr/local/lib/paperboat-selfhost/pbh install --relay-image r:1 --edge-image e:1")
        self.assertEqual(release.install({"install": "stand-in {relay} {edge}"}, "r 1", "e:1"), "stand-in 'r 1' e:1")


class Files(unittest.TestCase):
    def test_the_example_config_has_every_key_the_release_reads(self):
        import json, pathlib, re
        here = pathlib.Path(release.__file__).parent
        example = json.loads((here / "release.example.json").read_text())
        read = set(re.findall(r'self\.c(?:\.get\(|\[)"(\w+)"', (here / "release.py").read_text())) - {"state_dir"}
        self.assertEqual(read - set(example), set())


if __name__ == "__main__":
    unittest.main()
