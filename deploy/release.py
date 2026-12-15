#!/usr/bin/env python3
"""The release, every step gated (deploy/README.md "Release deploy"). Run on oracle from a checkout of origin/main:

  release.py <version>     the whole release: CI check, tag, build, deploy (the steps below), fleet check, publish (release_chain.py);
                           running it again resumes where it stopped
  release.py --config <release.json> --commit <sha> --server-image <ref> --relay-image <ref> --edge-image <ref> --pb-dir <dir>
                           only the deploy steps below (what the rehearsal runs)

Steps, in order; a red step rolls back that step and stops, nothing goes further:
  backup      pgBackRest on the database host: `check` (WAL archiving reaches the repository now) and the newest backup is
              under BACKUP_MAX_AGE old, so the restore point logged before the migrations can be restored (never automatic)
  migrations  migration_check.py on the migrations new since the serving server's commit: unsafe ones must be post-deploy
  clients     the release's pb-linux-<arch> (--pb-dir, by `uname -m`) on every canary_machines container as user pbt (`./pb install`, as
              tools/probe/canary-setup.sh does); red unless each one's `pb version --json` names the release commit.
              Before the switch: there is no compatibility between builds, so canaries left on the old pb fail against
              the new server (2026.12.05.2: the account canary's pair, right after promote)
  server      the server image's revision label must be the release commit; then pbh on the server host upgrades it
              (`pbh update --server-image`, helper/README.md "Upgrades": configuration check, restore point, pre-deploy
              migrations, the new server beside the serving one, upgrade_steps% of new clients each held
              upgrade_hold_seconds with no 5xx from the new server, 100%, the old server retired, post-deploy migrations).
              Meanwhile every vantage and the server 5xx count in support_report_groups are checked each interval; a red
              one stops pbh (`pbh update --abort`): every request goes back to the previous server
  regions     each region in order: pbh install of the new relay and edge, then the probes outside it (every vantage but the region's own, if it has one) are retried
              until one round is green (settle_seconds) and then stay green for region_seconds; red rolls that region back
  console     the console command (tools/console-prod.sh at this commit), which keeps the old slot when the new one fails
Exit: 0 done, 1 a step was red and rolled back, 2 a rollback failed or the post-deploy migrations failed (act by hand),
3 refused before anything changed (commit not on main, deploy lock held).
"""
import argparse, hashlib, importlib.util, json, re, shlex, subprocess, sys, threading, time
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
import main_commit  # noqa: E402

_spec = importlib.util.spec_from_file_location("gate", HERE / "gated-deploy.py")
gate = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(gate)

STEPS = ("backup", "migrations", "clients", "server", "regions", "console")
ARCH = {"x86_64": "amd64", "aarch64": "arm64"}  # `uname -m` in a canary container -> the release's pb-linux-<arch>
BACKUP_MAX_AGE = 48 * 3600  # a daily differential or weekly full (deploy/pgbackrest) ends within this
SERVER_5XX = ("select count(*) from paperboat.support_report_groups where last_seen >= '{since}' and http_status >= 500 "
              "and code <> 'edge_error_page' and stage <> 'http_unreported';")  # check-edges.sh's server5xx


PBH_STATE = gate.PBH_STATE
SERVING_IMAGE = gate.SERVER_IMAGE  # the image the server host's serving container runs
SERVED = 4  # pbh install's exit when it failed after the new server took every request: fix forward, never roll back
RESTORE_POINT = re.compile(r"Restore point \(UTC, before the first migration\): (\S+)")


# Prints the server's own Sentry DSN (PAPERBOAT_SENTRY_DSN of its settings file, which pbh keeps in server/secrets), or
# "disabled" without one;
# non-zero when unreadable. Placeholders are filled with str.replace, not format.
READ_SERVER_DSN = ("f={d}/server/secrets/sentry-dsn; sudo -n test -e \"$f\" || { echo disabled; exit 0; }; "
                   "sudo -n head -c 4096 \"$f\" || exit 4; echo")
DSN_RE = r"https://[A-Za-z0-9]+@[A-Za-z0-9.-]+(:[0-9]{1,5})?/[A-Za-z0-9/_-]+"
DSN_PATTERN = re.compile(DSN_RE)
# The DSN comes on stdin. Temp files live in /var/lib (root-only, same filesystem, never mounted into the containers,
# unlike the state directory); mv -T replaces a destination symlink instead of following it. A short or cut stdin
# (no trailing newline, not a whole DSN) leaves sentry-dsn as it was.
WRITE_NODE_SENTRY = ("sudo -n sh -c 'set -e; d=/var/lib/paperboat-selfhost; umask 077; "
                     "a=$(mktemp /var/lib/.pb-sentry-dsn.XXXXXX); b=$(mktemp /var/lib/.pb-sentry-env.XXXXXX); "
                     "trap \"rm -f \\\"$a\\\" \\\"$b\\\"\" EXIT; "
                     "head -c 4096 > \"$a\"; [ \"$(wc -l < \"$a\")\" -eq 1 ]; grep -Eqx \"" + DSN_RE + "\" \"$a\"; "
                     "echo {env} > \"$b\"; chmod 600 \"$a\"; chmod 644 \"$b\"; "
                     "mv -fT \"$a\" \"$d/sentry-dsn\"; mv -fT \"$b\" \"$d/sentry-environment\"'")


class Red(Exception):
    """A step failed; the message says why."""


def iso(t):
    return datetime.fromtimestamp(t, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class Release:
    def __init__(self, cfg, args, sh, local, wall=time.time, sleep=time.sleep, say=print, require_main=main_commit.require):
        self.c, self.a, self.sh, self.local = cfg, args, sh, local
        self.wall, self.sleep, self.say, self.require_main = wall, sleep, say, require_main
        self.state_path = Path(cfg.get("state_dir", Path.home() / ".local/state/paperboat-release")) / f"{args.commit}.json"
        self.state = {"commit": args.commit, "steps": {}}
        if self.state_path.exists():  # a rerun resumes: see run()
            try:
                earlier = json.loads(self.state_path.read_text())
                if earlier.get("commit") == args.commit:
                    self.state = earlier
            except ValueError:
                pass
        self.migrated = False  # pre-deploy migrations may have run: say the restore point
        self.since = ""
        self.regions_before = {}

    def save(self):
        self.state_path.parent.mkdir(parents=True, exist_ok=True)
        self.state_path.write_text(json.dumps(self.state, indent=1) + "\n")

    def serving_image(self):
        rc, out = self.sh(self.c["server_host"], SERVING_IMAGE)
        image = (out.strip().splitlines() or [""])[-1].strip()
        return (rc or (0 if image else 1)), image

    def must(self, rc, out, what):
        if rc != 0:
            raise Red(f"{what} failed (exit {rc}): {out.strip()[-300:]}")

    # Steps: each returns nothing or raises Red.
    def backup(self):
        db, pgbackrest = self.c["database_host"], self.c["pgbackrest"]
        rc, out = self.sh(db, f"{pgbackrest} check")
        self.must(rc, out, "pgbackrest check (WAL archiving to the backup repository)")
        rc, out = self.sh(db, f"{pgbackrest} --log-level-console=error info --output=json")
        self.must(rc, out, "pgbackrest info")
        stale = stale_backup(out, self.wall())
        if stale:
            raise Red(f"pgbackrest info: {stale}")

    def migrations(self):
        rc, image = self.serving_image()
        rc2, serving = self.sh(self.c["server_host"], "sudo -n " + gate.REVISION.format(shlex.quote(image.strip())))
        serving = serving.strip()
        self.must(rc or rc2 or not re.fullmatch(r"[0-9a-f]{40}", serving), f"{image} {serving}", "reading the serving server's commit")
        self.state["serving"] = {"image": image.strip(), "commit": serving}
        rc, out = self.local(f"python3 {shlex.quote(str(HERE / 'migration_check.py'))} {serving} {self.a.commit}")
        self.say(out.strip())
        self.must(rc, out, "the migration check")

    def hold(self, seconds, what, vantages=None, since=None):
        """Every check round runs to the end; red with every failure of the first red round."""
        deadline = self.wall() + seconds
        while True:
            failed = []
            for v in vantages if vantages is not None else self.c["vantages"]:
                rc, out = self.sh(v["host"], v["check"])
                if rc != 0:
                    failed.append(f"{v['name']}: {out.strip()[-300:] or f'exit {rc}'}")
            if since is not None:
                rc, out = self.local(self.c["sql"], SERVER_5XX.format(since=since))
                if rc != 0 or out.strip() != "0":
                    failed.append(f"server 5xx since {since}: {out.strip()[-200:] or f'exit {rc}'}")
            if failed:
                raise Red(f"{what}: " + "; ".join(failed))
            if self.wall() >= deadline:
                return
            self.sleep(self.c.get("interval", 60))

    def settle(self, seconds, what, vantages):
        """Before a region's hold: a new node reaches the probes late (the canary daemon's signed relay set refreshes on its own
        schedule, resolvers keep a name's earlier answer for its TTL), so the other regions' checks are retried until one round
        is green, for at most `seconds`; only then does the hold start, and the hold still has to stay green throughout."""
        deadline = self.wall() + seconds
        while True:
            try:
                return self.hold(0, what, vantages=vantages)
            except Red:
                if self.wall() >= deadline:
                    raise
            self.sleep(min(self.c.get("interval", 60), max(0, deadline - self.wall())))

    def clients(self):
        """Every canary machine gets the release's pb for its arch; every machine is tried and every failure named."""
        self.state["clients"] = {"sha256": {}, "machines": {}}  # compared with SHA256SUMS once it is published
        copy = ("cat >/home/pbt/pb.new && chmod 755 /home/pbt/pb.new && chown pbt:pbt /home/pbt/pb.new "
                "&& mv -f /home/pbt/pb.new /home/pbt/pb && sha256sum /home/pbt/pb")
        failed, upgraded = [], []
        for m in self.c["canary_machines"]:
            host, ct = m["host"], shlex.quote(m["container"])
            name = f"{host} {m['container']}"
            rc, out = self.sh(host, f"sudo -n docker exec {ct} uname -m")
            arch = ARCH.get(out.strip()) if rc == 0 else None
            if not arch:
                failed.append(f"{name}: no release pb for arch {out.strip()[-100:] or f'exit {rc}'}")
                continue
            path = Path(self.a.pb_dir) / f"pb-linux-{arch}"
            digest = self.state["clients"]["sha256"].setdefault(arch, hashlib.sha256(path.read_bytes()).hexdigest())
            rc, out = self.local(on(host, f"sudo -n docker exec -i {ct} sh -c {shlex.quote(copy)}") + f" < {shlex.quote(str(path))}")
            if rc != 0 or digest not in out:
                failed.append(f"{name}: copying pb: {out.strip()[-200:] or f'exit {rc}'}")
                continue
            rc, out = self.sh(host, as_pbt(ct, "./pb install"))  # a refused install (e.g. TUF) is red, never worked around
            if rc != 0:
                failed.append(f"{name}: pb install (exit {rc}): {out.strip()[-300:]}")
                continue
            rc, out = self.sh(host, as_pbt(ct, "/usr/local/bin/pb version --json"))
            try:
                data = json.loads((out.strip().splitlines() or ["{}"])[-1])  # stderr lines come first
                data = data.get("data", data)
            except (ValueError, AttributeError):
                data = {}
            self.state["clients"]["machines"][name] = data.get("version", "")
            upgraded.append(name)
            if rc != 0 or data.get("commit") != self.a.commit:
                failed.append(f"{name}: pb version reports {data or out.strip()[-200:]}, not {self.a.commit}")
        if failed:
            raise Red("canary clients: " + "; ".join(failed) + f"; already on the new pb (reinstall the old one by hand): "
                      f"{', '.join(upgraded) or 'none'}")

    def server(self):
        """pbh upgrades the server on its host while the vantages and the server 5xx count are checked every interval."""
        host, image = self.c["server_host"], shlex.quote(self.a.server_image)
        rc, out = self.sh(host, f"sudo -n docker image inspect {image} >/dev/null 2>&1 || sudo -n docker pull -q {image}")
        self.must(rc, out, f"pulling {self.a.server_image} on {host}")
        rc, label = self.sh(host, "sudo -n " + gate.REVISION.format(image))  # a stale tag must not ship an old build
        label = (label.strip().splitlines() or [""])[-1]
        self.must(rc or label != self.a.commit, label, f"{self.a.server_image} must be built from {self.a.commit} (its revision label)")
        self.migrated = True  # from here a failure leaves pre-deploy migrations applied
        self.since = self.state["since"] = iso(self.wall())  # server 5xx count from the pre-deploy migrations on
        hold, steps = int(self.c.get("upgrade_hold_seconds", 600)), str(self.c.get("upgrade_steps", "5,25,50"))
        command = f"sudo -n {gate.PBH} update --server-image {image} --hold {hold}s --steps {shlex.quote(steps)}"
        done = []
        worker = threading.Thread(target=lambda: done.append(self.sh(host, command, timeout=(steps.count(",") + 3) * hold + 3600)), daemon=True)
        worker.start()
        red = None
        while worker.is_alive():
            if red is None:
                try:
                    self.hold(0, "while the server upgrades", since=self.since)
                except Red as error:
                    red = error
            if red is not None:  # resent until pbh returns: an abort before its upgrade starts must not be missed
                self.sh(host, f"sudo -n {gate.PBH} update --abort")  # pbh sends every request back and reports the failure
            worker.join(self.c.get("interval", 60))
        worker.join()
        rc, out = done[0] if done else (1, "pbh did not report")
        self.say(out.strip()[-1500:])
        point = RESTORE_POINT.search(out)
        if point:
            self.state["restore_point"] = point.group(1)
        if rc == 0 and red is None:
            self.migrated = False
            return
        rc2, serving = self.serving_image()
        if rc == SERVED or (rc2 == 0 and serving == self.a.server_image):  # past pbh's switch: never "rolled back", fix forward
            self.migrated = False
            raise Fatal(f"the new server serves, but {red or 'the upgrade failed after the switch'}: {out.strip()[-300:]}")
        raise Red(f"{red}; pbh was stopped and the previous server serves" if red else
                  f"the server upgrade failed (exit {rc}), the previous server serves: {out.strip()[-300:]}")

    def regions(self):
        for region in self.c["regions"]:
            host = region["host"]
            if self.state.get("regions", {}).get(region["name"], {}).get("done"):
                self.say(f"{region['name']}: already on this release (an earlier run)")
                continue
            rc, out = self.sh(host, region.get("images", gate.EDGE_IMAGES))
            before = gate.parse_edge(out)
            self.must(rc or set(before) != {"relay", "edge"}, out, f"reading {region['name']}'s relay and edge images")
            self.regions_before[region["name"]] = before
            for image in (self.a.relay_image, self.a.edge_image):  # a stale tag must not ship an old build to a region
                if "revision" not in region:  # not on the node until pulled; pbh install then finds it local
                    rc, out = self.sh(host, f"sudo -n docker pull -q {shlex.quote(image)}")
                    self.must(rc, out, f"{region['name']}: pulling {image}")
                rc, label = self.sh(host, region.get("revision", "sudo -n " + gate.REVISION).format(shlex.quote(image)))
                label = (label.strip().splitlines() or [""])[-1]
                self.must(rc or label.strip() != self.a.commit, label,
                          f"{region['name']}: {image} must be built from {self.a.commit} (its revision label)")
            self.state.setdefault("regions", {})[region["name"]] = {"before": before}
            self.save()
            if "install" not in region:  # a staging stand-in has no pbh state directory
                self.write_sentry(region)
            rc, out = self.sh(host, install(region, self.a.relay_image, self.a.edge_image))
            try:
                self.must(rc, out, f"installing on {region['name']}")
                others = [v for v in self.c["vantages"] if v["name"] != region.get("vantage")]  # no "vantage": the probe device sits in no region
                what = f"{region['name']}: the probes outside it"
                self.settle(self.c.get("settle_seconds", 300), what + " (waiting for the new node to reach them)", others)
                self.hold(self.c.get("region_seconds", 600), what, vantages=others)
            except Red:
                self.current_region = region
                raise
            self.state["regions"][region["name"]]["done"] = True

    def server_dsn(self):
        """The server's own Sentry DSN (PAPERBOAT_SENTRY_DSN of its pbh settings file), read once; None when there is none to use.
        The DSN is never said, logged or put in a command line or the state."""
        if not hasattr(self, "_dsn"):
            self._dsn = None
            rc, out = self.sh(self.c["server_host"], READ_SERVER_DSN.replace("{d}", PBH_STATE))
            lines = out.splitlines()
            if rc == 0 and "disabled" in (line.strip() for line in lines):
                self.say("WARNING: the server has no Sentry DSN (PAPERBOAT_SENTRY_DSN in its pbh settings file); regions get none")
            else:
                found = [line.strip() for line in lines if DSN_PATTERN.fullmatch(line.strip())]
                if rc == 0 and len(found) == 1:
                    self._dsn = found[0]
                else:
                    self.say(f"WARNING: no usable server Sentry DSN on {self.c['server_host']} (exit {rc}); regions get none")
        return self._dsn

    def write_sentry(self, region):
        """Write the node's sentry-dsn (stdin only) and sentry-environment before pbh install; a failure only warns."""
        label = region.get("sentry_environment", "production")
        if label not in ("production", "canary"):
            self.say(f"WARNING: {region['name']}: sentry_environment must be production or canary; using production")
            label = "production"
        dsn = self.server_dsn()
        if dsn is None:
            self.say(f"WARNING: {region['name']}: no Sentry DSN written; its relay and edge report only with a DSN embedded in their images")
            return
        rc, _ = self.sh(region["host"], WRITE_NODE_SENTRY.replace("{env}", label), stdin=dsn + "\n")
        if rc != 0:  # the output is not said: it could echo the DSN
            self.say(f"WARNING: {region['name']}: writing the Sentry DSN failed (exit {rc}); the release goes on; the node's Sentry files may be partly updated")
        else:
            self.say(f"{region['name']}: Sentry DSN written (environment {label})")

    def console(self):
        rc, out = self.local(self.c["console"].format(commit=self.a.commit))
        self.say(out.strip()[-600:])
        self.must(rc, out, "the console deploy (it keeps the previous slot when the new one fails)")

    # Rollback of the red step only.
    def rollback(self, step):
        ok = True
        if step == "server":  # a crash or interrupt here: pbh sends every request back (a red step already asked)
            rc, out = self.sh(self.c["server_host"], f"sudo -n {gate.PBH} update --abort")
            ok = rc == 0
        if step == "regions" and getattr(self, "current_region", None):
            region, before = self.current_region, self.regions_before[self.current_region["name"]]
            rc, out = self.sh(region["host"], install(region, before["relay"], before["edge"]))
            self.say(f"rollback: {region['name']} back to {before} (exit {rc})")
            ok = rc == 0
        if self.migrated:  # pbh's logged restore point, else the time the upgrade started
            self.say(restore_advice(self.c["database_host"], restore_point(self.state.get("restore_point") or self.since)))
        return ok

    def run(self):
        try:
            if self.c.get("require_main", True):  # false only in tools/release-rehearsal.sh, which tests a ci/ branch
                self.require_main(self.a.commit)
        except main_commit.NotOnMain as error:
            self.say(f"refused: {error}; nothing was changed")
            return 3
        d = shlex.quote(self.c["directory"])
        missing = [f"pb-linux-{a}" for a in ARCH.values() if not (Path(self.a.pb_dir) / f"pb-linux-{a}").is_file()]
        if "canary_machines" not in self.c or (self.c["canary_machines"] and missing):
            self.say(f"refused: canary_machines in the config and {', '.join(missing)} in --pb-dir are needed; nothing was changed")
            return 3
        if str(self.state["steps"].get("server", "")).startswith("stopped"):
            self.say("refused: an earlier run stopped at the server step after the switch (the new server serves, its upgrade "
                     "did not finish): act by hand (deploy/README.md), then clear the state file; nothing was changed")
            return 2
        owner = shlex.quote(f"release {self.a.commit[:12]} {iso(self.wall())}")
        lock = shlex.quote(f"set -o noclobber; echo {owner} > {d}/deploy.lock")  # pbh made the directory, root-owned
        rc, holder = self.sh(self.c["server_host"], f"sudo -n sh -c {lock}")
        if rc != 0:
            self.say(f"refused: the deploy lock is held ({holder.strip()[-200:]}); nothing was changed")
            return 3
        try:
            # A rerun after the server upgrade resumes there: the new server serves, so backup..server are not repeated,
            # finished regions and the console are skipped. Before it every step is rolled back on red, so all run again.
            promoted = self.state["steps"].get("server") == "ok"
            for step in STEPS:
                if promoted and (STEPS.index(step) <= STEPS.index("server") or self.state["steps"].get(step) == "ok"):
                    self.say(f"== {step}: done by an earlier run")
                    continue
                self.say(f"== {step}")
                try:
                    getattr(self, step)()
                except Red as red:
                    self.say(f"RED at {step}: {red}")
                    self.state["steps"][step] = f"red: {str(red)[:300]}"
                    ok = self.rollback(step)
                    self.state["steps"][step] += "; rolled back" if ok else "; ROLLBACK FAILED"
                    return 1 if ok else 2
                except Fatal as fatal:
                    self.say(f"STOPPED at {step}: {fatal}")
                    self.state["steps"][step] = f"stopped: {str(fatal)[:300]}"
                    return 2
                except BaseException as error:  # a crash or an interrupt: undo this step (a server upgrade), then stop
                    self.say(f"CRASHED at {step}: {error!r}; rolling back this step")
                    self.state["steps"][step] = f"crashed: {error!r}"[:300]
                    self.state["steps"][step] += "; rolled back" if self.rollback(step) else "; ROLLBACK FAILED"
                    if not isinstance(error, Exception):
                        raise
                    return 2
                finally:
                    self.save()
                self.state["steps"][step] = "ok"
            self.say("release done")
            return 0
        finally:
            self.save()
            self.sh(self.c["server_host"], f"sudo -n rm -f {d}/deploy.lock")


class Fatal(Exception):
    """A step failed in a way no rollback undoes; a person acts."""


def install(region, relay, edge):
    """The region's install command: pbh install unless the config names another (a staging stand-in)."""
    template = region.get("install", f"sudo -n {gate.PBH} install --relay-image {{relay}} --edge-image {{edge}}")
    return template.format(relay=shlex.quote(relay), edge=shlex.quote(edge))


def on(host, script):
    """A command run locally that runs script on host (stdin passes through to it)."""
    return script if host == "local" else f"ssh -o BatchMode=yes {shlex.quote(host)} {shlex.quote(script)}"


def as_pbt(ct, command):
    return f"sudo -n docker exec -i -u pbt -e HOME=/home/pbt -w /home/pbt {ct} {command}"


def stale_backup(info, now):
    """Why `pgbackrest info --output=json` shows no recent good backup of the stanza, or "" when it does."""
    try:
        stanza = json.loads(info[info.find("["):])[0]  # log lines on stderr come back before the JSON
        if stanza["status"]["code"] != 0:
            return f"stanza status: {stanza['status'].get('message', stanza['status']['code'])}"
        newest = max(b["timestamp"]["stop"] for b in stanza["backup"] if not b.get("error"))
    except (ValueError, LookupError, TypeError):
        return "no good backup in the repository (or unreadable info)"
    if now - newest > BACKUP_MAX_AGE:
        return f"the newest backup ended {iso(newest)}, over {BACKUP_MAX_AGE // 3600} h ago"
    return ""


def restore_point(since):
    """The release's ISO time as restore-test.sh and pgbackrest --target take it: 'YYYY-MM-DD HH:MM:SS' (UTC)."""
    return since.replace("T", " ").rstrip("Z")


def restore_advice(db, since):
    return (f"Pre-deploy migrations may have run. The previous server keeps serving on them (they are additive). Restore only "
            f"if it fails because of them, and only after every server is stopped: on {db}, a pgBackRest point-in-time "
            f"restore to {since} UTC (deploy/pgbackrest/README.md 'Restore'). Never restore while a server serves.")


def shell(target, script, stdin=None, timeout=1800):
    command = ["sh", "-c", script] if target == "local" else ["ssh", "-o", "BatchMode=yes", target, script]
    try:
        done = subprocess.run(command, input=stdin, capture_output=True, text=True, timeout=timeout)
        return done.returncode, done.stdout + done.stderr
    except subprocess.TimeoutExpired:
        return 124, f"timed out: {script[:120]}"


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("version", nargs="?", help="the release version YYYY.MM.DD.N: the whole release (release_chain.py)")
    p.add_argument("--config", help="release.json (deploy/release.example.json; kept outside the checkout); default ~/.config/paperboat-release/release.json with a version")
    p.add_argument("--commit", help="40-hex release commit on origin/main; every image carries it")
    p.add_argument("--server-image")
    p.add_argument("--relay-image")
    p.add_argument("--edge-image")
    p.add_argument("--pb-dir", help="holds pb-linux-amd64 and pb-linux-arm64 (the tag run's candidate artifacts)")
    a = p.parse_args(argv)
    if a.version:
        import release_chain
        try:
            cfg = json.loads(Path(a.config or Path.home() / ".config/paperboat-release/release.json").read_text())
        except (OSError, ValueError) as error:
            print(f"refused: the release config is unreadable ({error}); nothing was changed")
            return 3

        def deploy(values):
            args = argparse.Namespace(**values)
            return Release(cfg, args, shell, lambda script, stdin=None: shell("local", script, stdin)).run()
        try:
            return release_chain.Chain(cfg, a.version, HERE.parent, deploy).go()
        except release_chain.Refused as refused:
            print(f"refused: {refused}; nothing was changed")
            return 3
    missing = [name for name in ("config", "commit", "server_image", "relay_image", "edge_image", "pb_dir") if not getattr(a, name)]
    if missing:
        p.error("give a version, or all of --config --commit --server-image --relay-image --edge-image --pb-dir (missing: " + ", ".join(missing) + ")")
    cfg = json.loads(Path(a.config).read_text())
    return Release(cfg, a, shell, lambda script, stdin=None: shell("local", script, stdin)).run()


if __name__ == "__main__":
    sys.exit(main())
