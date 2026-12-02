#!/usr/bin/env python3
"""Canary-gated deploy of the server and/or tunnel edges with automatic rollback (deploy/README.md step 6).

Runs on build host, next to the production canary (tools/probe/canary.py, user unit paperboat-canary):
  0. refuses (exit 8) unless every --commit (the commits whose images the deploy ships) is on origin/main, fetched
     now (a failed fetch refuses too). After the deploy command, every server, relay or edge image it switched to must carry one of them as its
     org.opencontainers.image.revision label; any other image is rolled back like a failed deploy (one whose label cannot be read after 3 tries holds
     the deploy instead: exit 9, no rollback);
     with --stage CMD: runs it first (deploy the candidate to staging and require a green staging canary,
     deploy/staging.py + deploy/staging-canary.sh); a failing stage refuses the deploy before prod or the lock is touched;
  1. refuses when the canary is red before the deploy (--force "<reason>" overrides);
  2. takes the deploy lock on the control-plane host and holds it to the end;
  3. notes the serving server image and every edge's relay/edge images;
  4. runs the deploy command (normally deploy/check-edges.sh --deploy '...', which keeps the 5xx check);
  5. waits up to --wait seconds for one full canary pass that started after the switch;
  6. if the deploy command failed or no pass came, rolls back everything that changed (server first,
     then each edge) to the noted images and runs the canary again to report the result. A server whose deploy
     applied migrations (rollout-server.py records the schema) is rolled back only when the schema-skew check
     passed for that pair (commit status paperboat/schema-skew/<previous> on the new commit, from
     tools/device-smoke/skew_check.sh); otherwise it keeps serving and an alert asks for a roll-forward fix.
Exit: 0 kept, 1 rolled back and green again, 2 rolled back and still red (or rollback failed),
3 refused (canary red before), 4 deploy lock held by someone else, 5 refused (staging failed),
6 red but the server was kept on the migrated schema: roll forward,
7 kept and green, but the deployed/<version> branch could not be recorded (tools/check_migrations.py reads it),
8 refused (a --commit is not on origin/main),
9 held: a switched image's revision label could not be read; nothing was rolled back, check by hand.
After a kept deploy the serving server's commit is pushed to origin as a new branch deployed/<version> (the image tag), never
forced: skipped when it already points at that commit, a failure when it points anywhere else.
"""
import argparse, json, os, re, shlex, subprocess, sys, time
from datetime import datetime, timezone
from pathlib import Path

import canary_nodes
import health_report
import main_commit

STATUS = Path.home() / ".local/state/paperboat-canary/status.json"  # alerts.log only (the gate's own alerts); the canary state is read from the nodes
FRESH = 300  # seconds a canary status counts as current; a run every 2 minutes, a broken run takes up to ~5 min
LABEL_TRIES, LABEL_RETRY_SECONDS = 3, 5  # reads of the switched images' labels before the deploy is held
PBH = "/usr/local/lib/paperboat-selfhost/pbh"
SERVER_IMAGE = ("docker inspect --format '{{{{.Config.Image}}}}' \"$(python3 -c \"import json;"
                "print(json.load(open('{d}/server-rollout.json'))['active'])\")\"")
REVISION = "docker image inspect --format '{{{{index .Config.Labels \"org.opencontainers.image.revision\"}}}}' {}"
SCHEMA_REFUSED = 3  # rollout-server.py: rollback across migrations without a schema-skew pass
REPO = Path(__file__).resolve().parent.parent
EDGE_IMAGES = "sudo -n docker ps --filter name=paperboat-pbh- --format '{{.Names}} {{.Image}}'"


def iso(t):
    return datetime.fromtimestamp(t, timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


def parse_edge(text):
    """{'relay': image, 'edge': image} from `docker ps` lines of one pbh installation."""
    images = {}
    for line in text.splitlines():
        name, _, image = line.strip().partition(" ")
        for role in ("relay", "edge"):
            if name.endswith("-" + role) and image:
                images[role] = image
    return images


class Gate:
    def __init__(self, args, sh, deploy, canary, wall=time.time, mono=time.monotonic, say=print, stage=None,
                 skew_status=None, alert=None, report=None, publish=None, require_main=None, sleep=time.sleep, status=None):
        self.a, self.sh, self.deploy, self.canary, self.stage = args, sh, deploy, canary, stage
        self.status = status or (lambda: read_status(self.a.canary_status))
        self.wall, self.mono, self.say = wall, mono, say
        self.skew_status, self.alert = skew_status or github_skew_status, alert or send_alert
        self.report = report or health_report.push
        self.publish = publish or publish_deployed
        self.require_main = require_main or main_commit.require
        self.sleep = sleep

    def record_deployed(self):
        """Push the serving server's commit as origin's deployed/<version>; (ok, message). Never raises."""
        try:
            rc, out = self.sh(self.a.server_host, SERVER_IMAGE.format(d=self.a.directory))
            image = out.strip()
            version = image.rsplit(":", 1)[-1] if ":" in image else ""
            rc2, rev = self.sh(self.a.server_host, REVISION.format(shlex.quote(image))) if rc == 0 and image else (1, "")
            commit = rev.strip()
            if not re.fullmatch(r"\d[\w.-]*", version) or not re.fullmatch(r"[0-9a-f]{40}", commit):
                return False, f"cannot name the deployed commit and version from image {image!r} (commit {commit!r})"
            return self.publish(commit, version)
        except Exception as error:  # the deploy is already healthy; only the record failed
            return False, f"deployed branch not recorded: {error}"

    def schema_skew_passed(self, previous, current):
        """True when skew_check.sh's schema stage passed for the previous server image on the current one's schema."""
        revisions = []
        for image in (previous, current):
            rc, out = self.sh(self.a.server_host, REVISION.format(shlex.quote(image)))
            if rc != 0 or not re.fullmatch(r"[0-9a-f]{40}", out.strip()):
                return False
            revisions.append(out.strip())
        return self.skew_status(revisions[1], "paperboat/schema-skew/" + revisions[0][:12]) == "success"

    def images(self):
        rc, out = self.sh(self.a.server_host, SERVER_IMAGE.format(d=self.a.directory))
        if rc != 0 or not out.strip():
            raise RuntimeError(f"could not read the serving server image on {self.a.server_host}")
        images = {"server": out.strip()}
        for edge in self.a.edge:
            rc, out = self.sh(edge, EDGE_IMAGES)
            parsed = parse_edge(out)
            if rc != 0 or set(parsed) != {"relay", "edge"}:
                raise RuntimeError(f"could not read the relay and edge images on edge {edge}")
            images[edge] = parsed
        return images

    def undeclared(self, before):
        """(why the switch is refused, why it could not be checked). The first is set only when a switched image's label was
        read and is a 40-hex commit that is not a --commit: only that is rolled back. An image or label that stays unreadable
        after a few tries (a transient `docker ps` gap, a failed ssh) sets the second: the deploy is held, never rolled back
        on a guess."""
        for attempt in range(LABEL_TRIES):
            if attempt:
                self.sleep(LABEL_RETRY_SECONDS)
            try:
                now = self.images()
            except RuntimeError as error:
                unreadable = f"the switched images could not be read: {error}"
                continue
            switched = []
            if now["server"] != before["server"]:
                switched.append((self.a.server_host, "", now["server"]))
            for edge in self.a.edge:
                switched += [(edge, "sudo -n ", image) for role, image in now[edge].items() if image != before[edge][role]]
            unreadable = ""
            for host, sudo, image in switched:
                rc, out = self.sh(host, sudo + REVISION.format(shlex.quote(image)))
                revision = out.strip()
                if rc != 0 or not re.fullmatch(r"[0-9a-f]{40}", revision):
                    unreadable = f"{host}: the revision label of {image} could not be read (exit {rc}: {revision[-100:] or 'empty'})"
                    break
                if revision not in self.a.commit:
                    return f"{host} switched to {image}, built from {revision}, which is not a --commit of this deploy", ""
            if not unreadable:
                return "", ""
        return "", unreadable

    def wait_green(self, after):
        """(True, run) once a canary run that started at or after `after` (epoch seconds) passes, within --wait; else
        (False, the last such run or None). A run that started earlier is never judged: the deploy's own edge drain can
        cut the WebSocket it holds."""
        deadline, judged = self.mono() + self.a.wait, None
        while self.mono() < deadline:
            last = self.canary()
            run = (last or {}).get("last") or {}
            if run.get("started", "") < iso(after):
                continue
            judged = run
            if last.get("red") is False and run.get("ok") is True:
                return True, run
        return False, judged

    def rollback(self, before):
        """(every rollback step worked, the server was kept because its deploy migrated without a schema-skew pass)"""
        now, ok, kept = self.images(), True, False
        if now["server"] != before["server"]:
            d = shlex.quote(self.a.directory)
            skew = " --schema-skew-ok" if self.schema_skew_passed(before["server"], now["server"]) else ""
            self.say(f"rollback: server {now['server']} -> {before['server']}")
            rc, out = self.sh(self.a.server_host, f"python3 {d}/rollout-server.py --directory {d} --reap; "
                              f"python3 {d}/rollout-server.py --directory {d} --rollback{skew} --image {shlex.quote(before['server'])}")
            if rc == SCHEMA_REFUSED:
                kept = True
                message = (f"DEPLOY RED, SERVER KEPT: {self.a.what}: server {now['server']} stays on the migrated schema "
                           f"(rollback to {before['server']} has no passing schema-skew check). Roll forward with a fix. "
                           f"{out.strip()[-300:]}")
                self.say(message)
                self.alert(message)
            else:
                ok &= rc == 0 or bool(self.say(f"rollback: server rollout failed (exit {rc}): {out[-300:]}"))
        for edge in self.a.edge:
            if now[edge] != before[edge]:
                b = before[edge]
                self.say(f"rollback: edge {edge} {now[edge]} -> {b}")
                rc, out = self.sh(edge, f"sudo -n {PBH} install --relay-image {shlex.quote(b['relay'])} "
                                  f"--edge-image {shlex.quote(b['edge'])}")
                ok &= rc == 0 or bool(self.say(f"rollback: edge {edge} failed (exit {rc}): {out[-300:]}"))
        return ok, kept

    def run(self):
        for commit in self.a.commit:
            try:
                self.require_main(commit)
            except main_commit.NotOnMain as error:
                self.say(f"refused: {error}; prod was not touched")
                return 8
        if self.stage is not None and (code := self.stage()) != 0:
            self.say(f"refused: the staging step failed (exit {code}); fix staging or the build first, prod was not touched")
            return 5
        status = self.status()
        if not status or self.wall() - parse_iso(status.get("updated")) > FRESH:
            status = self.canary()
        red = not status or status.get("red") is not False
        if red and not self.a.force:
            failed = [s["step"] for s in ((status or {}).get("last") or {}).get("steps", []) if not s.get("ok")]
            self.say(f"refused: the production canary is red before the deploy ({', '.join(failed) or 'no result'}); "
                     "fix it first, or pass --force '<reason>'")
            return 3
        if red:
            self.say(f"forced past a red canary: {self.a.force}")
        owner = f"{self.a.what} {iso(self.wall())}" + (f" forced: {self.a.force}" if red else "")
        rc, out = self.sh(self.a.server_host, f"set -o noclobber; echo {shlex.quote(owner)} > {self.a.directory}/deploy.lock")
        if rc != 0:
            _, holder = self.sh(self.a.server_host, f"cat {self.a.directory}/deploy.lock")
            self.say(f"deploy lock is held: {holder.strip()}; wait for it, do not remove it")
            return 4
        try:
            before = self.images()
            self.say(f"before: {json.dumps(before)}")
            code = self.deploy()
            switched = self.wall()
            stray = ""
            if code == 0:
                stray, unreadable = self.undeclared(before)
                if unreadable:
                    message = (f"DEPLOY HELD: {self.a.what}: {unreadable} after {LABEL_TRIES} tries. Nothing was rolled back; "
                               "check the switched images' org.opencontainers.image.revision labels by hand, then roll back "
                               "(rollout-server.py --rollback, pbh install) or keep.")
                    self.say(message)
                    self.alert(message)
                    self.report("deploy", {"rolled_back": False, "kept_migrated": False, "held": True, "what": self.a.what[:200],
                                           "reason": unreadable[:300], "at": iso(self.wall())})
                    return 9
            if code != 0:
                reason = f"the deploy command failed (exit {code})"
            elif stray:
                reason = stray
            else:
                green, run = self.wait_green(switched)
                if green:
                    self.report("deploy", {"rolled_back": False, "kept_migrated": False, "what": self.a.what[:200],
                                           "at": iso(self.wall())})
                    ok, message = self.record_deployed()
                    self.say(message)
                    self.say(f"kept: canary green after the switch (run {run['started']})")
                    if not ok:
                        self.alert(f"deploy kept and green, but deployed/<version> was not recorded: {message}")
                    return 0 if ok else 7
                failed = [s["step"] for s in (run or {}).get("steps", []) if not s.get("ok")]
                reason = f"no green canary run within {self.a.wait} s of the switch (failing: {', '.join(failed) or 'no result'})"
            self.say(f"rolling back: {reason}")
            outcome = {"rolled_back": True, "kept_migrated": False, "what": self.a.what[:200], "reason": reason[:300],
                       "deploy_failed": code != 0, "at": iso(self.wall())}
            try:
                ok, kept = self.rollback(before)
            except Exception:
                self.report("deploy", {**outcome, "rollback_ok": False})
                raise
            outcome.update(rolled_back=not kept, kept_migrated=kept, rollback_ok=ok)
            self.report("deploy", outcome)  # before the canary verdict, which can take minutes or fail
            green, run = self.wait_green(self.wall())
            self.report("deploy", {**outcome, "green_after": green})
            self.say(f"after rollback: canary {'green' if green else 'still red'}"
                     + ("" if ok else "; a rollback step failed, see above")
                     + ("; the server was kept on the migrated schema: roll forward" if kept else ""))
            return 6 if kept else 1 if ok and green else 2
        finally:
            self.sh(self.a.server_host, f"rm -f {self.a.directory}/deploy.lock")


def publish_deployed(commit, version):
    """Create origin's refs/heads/deployed/<version> at `commit` as a new branch only (no force); (ok, message).
    Run from this repository's checkout, which must have the commit."""
    ref = f"refs/heads/deployed/{version}"
    try:
        listed = subprocess.run(["git", "ls-remote", "origin", ref], cwd=REPO, capture_output=True, text=True, timeout=120)
        if listed.returncode != 0:
            return False, f"deployed branch not recorded: git ls-remote failed: {listed.stderr.strip()[:200]}"
        existing = listed.stdout.split()[0] if listed.stdout.strip() else ""
        if existing == commit:
            return True, f"deployed/{version} already at {commit[:12]}"
        if existing:
            return False, (f"deployed/{version} already exists at {existing[:12]}, not the deployed commit {commit[:12]}; "
                           "left unchanged")
        pushed = subprocess.run(["git", "push", "origin", f"{commit}:{ref}"], cwd=REPO, capture_output=True, text=True,
                                timeout=300)
    except (OSError, subprocess.TimeoutExpired) as error:
        return False, f"deployed branch not recorded: {error}"
    if pushed.returncode != 0:
        return False, f"deployed branch not recorded: git push failed: {pushed.stderr.strip()[:200]}"
    return True, f"recorded deployed/{version} at {commit[:12]}"


def github_skew_status(commit, context):
    """State of a commit status from GitHub ('' when unknown); run from a checkout of the repository."""
    jq = f'[.statuses[] | select(.context == "{context}")][0].state // ""'
    try:
        done = subprocess.run(["gh", "api", f"repos/{{owner}}/{{repo}}/commits/{commit}/status", "--jq", jq],
                              capture_output=True, text=True, timeout=60)
    except (OSError, subprocess.TimeoutExpired):
        return ""
    return done.stdout.strip() if done.returncode == 0 else ""


def send_alert(message):
    """The canary's alert path: its alerts.log (admin panel bell via the canary) and the coordinator thread."""
    try:
        with open(STATUS.parent / "alerts.log", "a") as log:
            log.write(f"{iso(time.time())} {message}\n")
    except OSError:
        pass
    if thread := os.environ.get("CANARY_ALERT_THREAD"):
        try:
            subprocess.run(["t3", "thread", "send", thread, message], timeout=30, capture_output=True)
        except (OSError, subprocess.TimeoutExpired):
            pass


def read_status(path):
    try:
        return json.loads(Path(path).read_text())
    except (OSError, ValueError):
        return None


def parse_iso(text):
    try:
        return datetime.strptime(text, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=timezone.utc).timestamp()
    except (TypeError, ValueError):
        return 0


def shell(target, script):
    command = ["sh", "-c", script] if target == "local" else ["ssh", "-o", "BatchMode=yes", target, script]
    try:
        done = subprocess.run(command, capture_output=True, text=True, timeout=900)
        return done.returncode, done.stdout + done.stderr
    except subprocess.TimeoutExpired:
        return 124, f"timed out: {script[:120]}"


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--what", required=True, help="worktree and what is deployed, written into the deploy lock")
    p.add_argument("--stage", default="", help="staging step, run with sh -c before anything else; must exit 0")
    p.add_argument("--deploy", required=True, help="the deploy command, run with sh -c on this host")
    p.add_argument("--commit", action="append", required=True,
                   help="full sha of a commit whose images the deploy command switches to (repeatable); must be on origin/main")
    p.add_argument("--server-host", required=True, help="ssh target of the control-plane host")
    p.add_argument("--directory", default="/opt/paperboat", help="deployment directory on the control-plane host")
    p.add_argument("--edge", action="append", default=[], help="edge host: 'local' or an ssh target (repeatable)")
    p.add_argument("--wait", type=int, default=420, help="seconds to wait for a green canary after the switch")
    p.add_argument("--force", default="", help="deploy although the canary is red; the reason is required")
    p.add_argument("--canary-host", action="append", default=[], required=True,
                   help="ssh target of a node that runs a canary controller (repeatable, all of them): red if any is red")
    a = p.parse_args(argv)

    def canary():
        return canary_nodes.run_all(a.canary_host)

    def deploy():
        return subprocess.run(["sh", "-c", a.deploy]).returncode

    def stage():
        return subprocess.run(["sh", "-c", a.stage]).returncode

    try:
        return Gate(a, shell, deploy, canary, stage=stage if a.stage else None, status=lambda: canary_nodes.status(a.canary_host)).run()
    except RuntimeError as error:  # the lock is already released; nothing was rolled back
        print(f"gate stopped: {error}")
        return 2


if __name__ == "__main__":
    sys.exit(main())
