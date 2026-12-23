#!/usr/bin/env python3
"""Gated deploy of the server and/or tunnel edges with automatic rollback (deploy/README.md step 6).

Runs on build host. Its verdict is the direct checks (deploy/direct_checks.py) and the server 5xx count, nothing else:
  0. refuses (exit 8) unless every --commit (the commits whose images the deploy ships) is on origin/main, fetched
     now (a failed fetch refuses too). After the deploy command, every server, relay or edge image it switched to must carry one of them as its
     org.opencontainers.image.revision label; any other image is rolled back like a failed deploy (one whose label cannot be read after 3 tries holds
     the deploy instead: exit 9, no rollback);
  1. refuses when a direct check is red before the deploy (--force "<reason>" overrides);
  2. takes the deploy lock on the control-plane host and holds it to the end;
  3. notes the serving server image and every edge's relay/edge images;
  4. runs the deploy command (normally deploy/check-edges.sh --deploy '...', which keeps the 5xx check);
  5. runs the direct checks and the server 5xx count since the deploy began for HOLD seconds after the switch;
  6. if the deploy command failed or one of those is red, rolls back everything that changed (server first,
     then each edge) to the noted images and runs the direct checks again to report the result. The server goes back
     through pbh (`pbh update --server-image <previous> --force`), which refuses a server older than a
     post-deployment migration that ran (exit 3) unless the schema-skew check passed for that pair (commit status
     paperboat/schema-skew/<previous> on the new commit, from tools/device-smoke/skew_check.sh; then
     --schema-skew-ok); refused, the new server keeps serving and an alert asks for a roll-forward fix.
Exit: 0 kept, 1 rolled back and green again, 2 rolled back and still red (or rollback failed),
3 refused (a direct check red before), 4 deploy lock held by someone else,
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

import direct_checks
import health_report
import main_commit

ALERTS = Path.home() / ".local/state/paperboat-canary/alerts.log"  # tools/probe/alerts_relay.py carries it to the status page
HOLD, INTERVAL = 300, 60  # seconds the checks must stay green after the switch, and between two rounds
LABEL_TRIES, LABEL_RETRY_SECONDS = 3, 5  # reads of the switched images' labels before the deploy is held
PBH = "/usr/local/lib/paperboat-selfhost/pbh"
PBH_STATE = "/var/lib/paperboat-selfhost"
# The server host runs pbh (helper/README.md "Server"): the image of the server container in its serving slot, as it
# runs (server.json is what pbh wants, which an unfinished upgrade has already changed).
SERVER_IMAGE = ("s=$(sudo -n cat " + PBH_STATE + "/server/slot 2>/dev/null || echo a); "
                "sudo -n docker ps --filter label=io.paperboat.pbh-owner --format '{{.Names}} {{.Image}}' | "
                "awk -v s=\"-server-$s\" 'substr($1, length($1) - length(s) + 1) == s {print $2}'")
REVISION = "docker image inspect --format '{{{{index .Config.Labels \"org.opencontainers.image.revision\"}}}}' {}"
SCHEMA_REFUSED = 3  # pbh: no going back across a post-deployment migration without a schema-skew pass
# A forced pbh rollback is bounded by pbh at ~81 min (install 10m, two migrations 30m each, stream drain 10m30s).
ROLLBACK_TIMEOUT = 100 * 60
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
    def __init__(self, args, sh, deploy, checks, errors, wall=time.time, say=print,
                 skew_status=None, alert=None, report=None, publish=None, require_main=None, sleep=time.sleep):
        """checks() is {check: why} of the red direct checks; errors(since) says why the server's 5xx count is red, or ""."""
        self.a, self.sh, self.deploy, self.checks, self.errors = args, sh, deploy, checks, errors
        self.wall, self.say = wall, say
        self.skew_status, self.alert = skew_status or github_skew_status, alert or send_alert
        self.report = report or health_report.push
        self.publish = publish or publish_deployed
        self.require_main = require_main or main_commit.require
        self.sleep = sleep

    def record_deployed(self):
        """Push the serving server's commit as origin's deployed/<version>; (ok, message). Never raises."""
        try:
            rc, out = self.sh(self.a.server_host, SERVER_IMAGE)
            image = out.strip()
            version = image.rsplit(":", 1)[-1] if ":" in image else ""
            rc2, rev = self.sh(self.a.server_host, "sudo -n " + REVISION.format(shlex.quote(image))) if rc == 0 and image else (1, "")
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
            rc, out = self.sh(self.a.server_host, "sudo -n " + REVISION.format(shlex.quote(image)))
            if rc != 0 or not re.fullmatch(r"[0-9a-f]{40}", out.strip()):
                return False
            revisions.append(out.strip())
        return self.skew_status(revisions[1], "paperboat/schema-skew/" + revisions[0][:12]) == "success"

    def images(self):
        rc, out = self.sh(self.a.server_host, SERVER_IMAGE)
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
                switched.append((self.a.server_host, "sudo -n ", now["server"]))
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

    def hold_green(self, since):
        """Why production is red within HOLD seconds of the switch, or "" when it stayed green."""
        deadline = self.wall() + HOLD
        while True:
            why = [f"{check}: {error}" for check, error in self.checks().items()]
            if errors := self.errors(since):
                why.append(errors)
            if why or self.wall() >= deadline:
                return "; ".join(why)
            self.sleep(INTERVAL)

    def rollback(self, before):
        """(every rollback step worked, the server was kept because its deploy migrated without a schema-skew pass)"""
        now, ok, kept = self.images(), True, False
        if now["server"] != before["server"]:
            skew = " --schema-skew-ok" if self.schema_skew_passed(before["server"], now["server"]) else ""
            self.say(f"rollback: server {now['server']} -> {before['server']}")
            # --force: the previous server replaces the red one outright, no traffic steps.
            rc, out = self.sh(self.a.server_host, f"sudo -n {PBH} update --server-image {shlex.quote(before['server'])} --force{skew}",
                              timeout=ROLLBACK_TIMEOUT)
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
        red = self.checks()
        if red and not self.a.force:
            self.say("refused: production is red before the deploy (" + "; ".join(f"{check}: {why}" for check, why in red.items())
                     + "); fix it first, or pass --force '<reason>'")
            return 3
        if red:
            self.say(f"forced past red checks: {self.a.force}")
        owner = f"{self.a.what} {iso(self.wall())}" + (f" forced: {self.a.force}" if red else "")
        # pbh made the directory, root-owned.
        lock = f"set -o noclobber; echo {shlex.quote(owner)} > {self.a.directory}/deploy.lock"
        rc, out = self.sh(self.a.server_host, f"sudo -n sh -c {shlex.quote(lock)}")
        if rc != 0:
            _, holder = self.sh(self.a.server_host, f"cat {self.a.directory}/deploy.lock")
            self.say(f"deploy lock is held: {holder.strip()}; wait for it, do not remove it")
            return 4
        try:
            before = self.images()
            self.say(f"before: {json.dumps(before)}")
            since = iso(self.wall())
            code = self.deploy()
            stray = ""
            if code == 0:
                stray, unreadable = self.undeclared(before)
                if unreadable:
                    message = (f"DEPLOY HELD: {self.a.what}: {unreadable} after {LABEL_TRIES} tries. Nothing was rolled back; "
                               "check the switched images' org.opencontainers.image.revision labels by hand, then roll back "
                               "(pbh update --server-image, pbh install) or keep.")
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
                reason = self.hold_green(since)
                if not reason:
                    self.report("deploy", {"rolled_back": False, "kept_migrated": False, "what": self.a.what[:200],
                                           "at": iso(self.wall())})
                    ok, message = self.record_deployed()
                    self.say(message)
                    self.say(f"kept: every check stayed green for {HOLD} s after the switch")
                    if not ok:
                        self.alert(f"deploy kept and green, but deployed/<version> was not recorded: {message}")
                    return 0 if ok else 7
            self.say(f"rolling back: {reason}")
            outcome = {"rolled_back": True, "kept_migrated": False, "what": self.a.what[:200], "reason": reason[:300],
                       "deploy_failed": code != 0, "at": iso(self.wall())}
            try:
                ok, kept = self.rollback(before)
            except Exception:
                self.report("deploy", {**outcome, "rollback_ok": False})
                raise
            outcome.update(rolled_back=not kept, kept_migrated=kept, rollback_ok=ok)
            self.report("deploy", outcome)  # before the verdict below, which can take minutes
            red = self.checks()
            green = not red
            self.report("deploy", {**outcome, "green_after": green})
            self.say(f"after rollback: {'green' if green else 'still red: ' + '; '.join(f'{check}: {why}' for check, why in red.items())}"
                     + ("" if ok else "; a rollback step failed, see above")
                     + ("; the server was kept on the migrated schema: roll forward" if kept else ""))
            return 6 if kept else 1 if ok and green else 2
        finally:
            self.sh(self.a.server_host, f"sudo -n rm -f {self.a.directory}/deploy.lock")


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
    """alerts.log, and the coordinator thread when one is named."""
    try:
        with open(ALERTS, "a") as log:
            log.write(f"{iso(time.time())} {message}\n")
    except OSError:
        pass
    if thread := os.environ.get("CANARY_ALERT_THREAD"):
        try:
            subprocess.run(["t3", "thread", "send", thread, message], timeout=30, capture_output=True)
        except (OSError, subprocess.TimeoutExpired):
            pass


def shell(target, script, timeout=900):
    command = ["sh", "-c", script] if target == "local" else ["ssh", "-o", "BatchMode=yes", target, script]
    try:
        done = subprocess.run(command, capture_output=True, text=True, timeout=timeout)
        return done.returncode, done.stdout + done.stderr
    except subprocess.TimeoutExpired:
        return 124, f"timed out: {script[:120]}"


def main(argv=None):
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--what", required=True, help="worktree and what is deployed, written into the deploy lock")
    p.add_argument("--deploy", required=True, help="the deploy command, run with sh -c on this host")
    p.add_argument("--commit", action="append", required=True,
                   help="full sha of a commit whose images the deploy command switches to (repeatable); must be on origin/main")
    p.add_argument("--server-host", required=True, help="ssh target of the control-plane host")
    p.add_argument("--directory", default="/opt/paperboat", help="directory of the deploy lock on the control-plane host")
    p.add_argument("--edge", action="append", default=[], help="edge host: 'local' or an ssh target (repeatable)")
    p.add_argument("--force", default="", help="deploy although a direct check is red; the reason is required")
    p.add_argument("--config", default=str(Path.home() / ".config/paperboat-release/release.json"),
                   help="release.json (deploy/release.example.json): its direct_checks and sql")
    a = p.parse_args(argv)

    cfg = json.loads(Path(a.config).read_text())

    def deploy():
        return subprocess.run(["sh", "-c", a.deploy]).returncode

    try:
        return Gate(a, shell, deploy, lambda: direct_checks.failures(cfg), lambda since: direct_checks.server_errors(cfg, since)).run()
    except RuntimeError as error:  # the lock is already released; nothing was rolled back
        print(f"gate stopped: {error}")
        return 2


if __name__ == "__main__":
    sys.exit(main())
