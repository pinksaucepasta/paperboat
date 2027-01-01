"""The whole release as one command, `tools/release/release.py <version>` (tools/release/README.md "Release deploy"). Run on the release machine, from a
checkout of origin/main: it is a stable local process, so it may wait on GitHub runs for hours; no GitHub job ever waits for
this host or connects to it. Phases, in order; each result is kept in ~/.local/state/paperboat-release/release-<version>.json,
so running the same command again resumes where it stopped (a finished phase is not repeated; the deploy engine resumes by itself):

  ci       main's HEAD must have a fully green `CI` check (test.yml: macOS, Windows, every CircleCI job); waited for (60 min), refused when red.
  tag      the annotated tag <version> on HEAD, pushed. The tag workflow builds the five products and the images, reads the commit's CI
           verdict (ci-gate), rehearses the release (tools/release/release-rehearsal.sh), runs the skew check (tools/release/skew.sh) and, only
           when all of that is green, creates the DRAFT release (qualified bytes, signed SHA256SUMS). It publishes nothing.
  build    waits for that run and requires it green.
  next     makes the draft release public (not Latest) and dispatches the publish run of release.yml with channel=next: it signs
           the release into the next channel (next/… TUF targets), which only machines routed to next follow. Stable, Latest
           and every other machine are unchanged.
  deploy   release.py's steps (backup .. console) with the run's images and pb binaries. Red: that step is rolled back, the release
           stays out of stable and is never marked Latest (it is already public in next), exit 1/2/3 as release.py.
  fleet    every public version endpoint (tools/release/check_fleet_deployed.py, repository variable PAPERBOAT_FLEET) reports this commit.
  publish  dispatches the publish run of release.yml (channel=stable) and waits for it: it signs the release into stable TUF metadata
           fresh (versions chain on the live origin, so it cannot be pre-signed), activates it, marks the release Latest and publishes
           the self-host bundle. A release whose deploy or fleet check is red never gets here, so it never reaches stable.
"""
import json, re, shlex, subprocess, sys, tempfile, time
from pathlib import Path

PHASES = ("ci", "tag", "build", "next", "deploy", "fleet", "publish")
VERSION = re.compile(r"\d{4}\.\d{2}\.\d{2}\.(0|[1-9][0-9]*)")


class Refused(Exception):
    """A phase cannot start or is red; the message says why. Nothing was changed on the fleet unless the phase is deploy."""


def execute(command, input=None, timeout=300):
    try:
        done = subprocess.run(command, input=input, capture_output=True, text=True, timeout=timeout)
        return done.returncode, done.stdout + done.stderr
    except subprocess.TimeoutExpired:
        return 124, f"timed out: {' '.join(command)[:120]}"


class Chain:
    def __init__(self, cfg, version, root, deploy, run=execute, say=print, wall=time.time, sleep=time.sleep):
        """deploy(args) -> release.py's exit code; run(command, input, timeout) -> (rc, output)."""
        if not VERSION.fullmatch(version):
            raise Refused(f"{version!r} is not a release version (YYYY.MM.DD.N)")
        self.c, self.v, self.root, self.deploy = cfg, version, Path(root), deploy
        self.run_, self.say, self.wall, self.sleep = run, say, wall, sleep
        self.path = Path(cfg.get("state_dir", Path.home() / ".local/state/paperboat-release")) / f"release-{version}.json"
        self.state = json.loads(self.path.read_text()) if self.path.exists() else {"version": version, "phases": {}}

    # helpers
    def save(self):
        self.path.parent.mkdir(parents=True, exist_ok=True)
        self.path.write_text(json.dumps(self.state, indent=1) + "\n")

    def out(self, command, what, input=None, timeout=300):
        rc, text = self.run_(command, input, timeout)
        if rc != 0:
            raise Refused(f"{what} failed (exit {rc}): {text.strip()[-300:]}")
        return text.strip()

    def git(self, *args, what=None):
        return self.out(["git", "-C", str(self.root), *args], what or f"git {args[0]}")

    def gh(self, *args, what=None, timeout=300):
        return self.out(["gh", *args], what or f"gh {args[0]} {args[1] if len(args) > 1 else ''}", timeout=timeout)

    # phases
    def ci(self):
        """Main's HEAD must have a fully green `CI` check before anything is tagged: waited for (60 min at most), refused when red."""
        sha = self.state["sha"]
        deadline = self.wall() + 3600
        while True:
            # Only the CI of the run on main counts (a cancelled copy of the same SHA on a temporary branch is not its verdict).
            suites = self.gh("api", f"repos/{self.repo}/commits/{sha}/check-suites?per_page=100", "--jq",
                             '[.check_suites[] | select(.head_branch == "main") | .id] | tojson', what="reading the check suites")
            state = self.gh("api", f"repos/{self.repo}/commits/{sha}/check-runs?check_name=CI&per_page=100", "--jq",
                            f'[.check_runs[] | select(.name == "CI" and (.check_suite.id as $s | {suites} | index($s)))] | sort_by(.id) | last '
                            '| if . == null then "missing" else (.conclusion // "pending") end', what="reading the CI check")
            if state == "success":
                return
            if state not in ("pending", "missing") or self.wall() >= deadline:
                raise Refused(f"the CI check of main's HEAD {sha} is {state}: fix main first; nothing was changed")
            self.say(f"the CI check of {sha[:12]} is {state}; waiting")
            self.sleep(30)

    def tag(self):
        sha, v = self.state["sha"], self.v
        self.git("fetch", "-q", "origin", "main", what="fetching origin/main")
        if self.git("rev-parse", "origin/main") != sha:  # main moved while CI was waited for
            raise Refused(f"origin/main moved from {sha} while the CI check was waited for: run this command again")
        rc, remote = self.run_(["git", "-C", str(self.root), "ls-remote", "origin", f"refs/tags/{v}", f"refs/tags/{v}^{{}}"], None, 120)
        if rc != 0:
            raise Refused(f"reading the tags of origin failed (exit {rc}): {remote.strip()[-200:]}")
        peeled = {line.split()[1]: line.split()[0] for line in remote.splitlines() if len(line.split()) == 2}
        existing = peeled.get(f"refs/tags/{v}^{{}}") or peeled.get(f"refs/tags/{v}")
        if existing and existing != sha:
            raise Refused(f"tag {v} already exists at {existing}, not main's HEAD {sha}: use the next version")
        if not existing:
            rc, local = self.run_(["git", "-C", str(self.root), "rev-parse", "-q", "--verify", f"refs/tags/{v}^{{commit}}"], None, 60)
            if rc == 0 and local.strip() != sha:  # a tag an earlier, interrupted run made at a commit main has left behind
                self.git("tag", "-d", v, what=f"deleting the stale local tag {v}")
                rc = 1
            if rc != 0:
                self.git("tag", "-a", v, "-m", f"Release {v}", sha)
            self.git("push", "origin", f"refs/tags/{v}", what=f"pushing tag {v}")

    def build(self):
        sha, v = self.state["sha"], self.v
        run = ""
        for _ in range(60):  # the push run appears within seconds of the tag
            run = self.gh("run", "list", "--repo", self.repo, "--workflow", "release.yml", "--event", "push", "--branch", v, "--limit", "10",
                          "--json", "databaseId,headSha", "--jq", f'[.[] | select(.headSha == "{sha}")][0].databaseId // empty')
            if run:
                break
            self.sleep(10)
        if not run:
            raise Refused(f"no tag-push run of release.yml for {v} at {sha}")
        self.state["run"] = run
        self.save()
        while True:  # polled, not `gh run watch`; a failed poll ends this phase and the command resumes here when run again
            status = self.gh("run", "view", run, "--repo", self.repo, "--json", "status,conclusion", "--jq", '.status + ":" + .conclusion')
            if status.startswith("completed"):
                break
            self.sleep(60)
        if status != "completed:success":
            raise Refused(f"the tag-push run {run} is {status}; the tag stays, nothing is deployed or published (fix, tag the next version)")

    def deploy_phase(self):
        sha, v = self.state["sha"], self.v
        self.state.pop("deploy_exit", None)
        if self.git("rev-parse", "HEAD") != sha:  # the deploy's own code (migration_check.py, gated_deploy.py) must be the release commit's
            raise Refused(f"this checkout is not at the release commit {sha}: git checkout --detach {sha}, then run this command again")
        images = {}
        with tempfile.TemporaryDirectory() as d:  # pbh takes an image only by its content: the digests the tag's run pushed
            for kind in ("server-ee", "relay", "edge"):
                self.gh("run", "download", self.state["run"], "--repo", self.repo, "--name", f"paperboat-image-digest-{kind}", "--dir", d, what=f"reading the {kind} image's digest")
                digest = (Path(d) / f"{kind}.digest").read_text().strip()
                if not re.fullmatch(r"sha256:[0-9a-f]{64}", digest):
                    raise Refused(f"the run {self.state['run']} names no digest for the {kind} image")
                images[kind] = f"ghcr.io/{self.repo.lower()}/{kind}:{v}@{digest}"
        host = self.c["server_host"]
        self.run_(["ssh", "-o", "BatchMode=yes", host, "docker logout ghcr.io"], None, 60)  # a login an interrupted run left behind
        # The server-ee image is private: the server host pulls it with this host's GitHub login for the length of the deploy.
        user = self.gh("api", "user", "-q", ".login")
        token = self.gh("auth", "token")
        self.out(["ssh", "-o", "BatchMode=yes", host, f"docker login ghcr.io -u {shlex.quote(user)} --password-stdin"], "the registry login on the server host", input=token + "\n")
        try:
            code = self.deploy(dict(commit=sha, server_image=images["server-ee"], relay_image=images["relay"], edge_image=images["edge"]))
        finally:
            self.run_(["ssh", "-o", "BatchMode=yes", host, "docker logout ghcr.io"], None, 60)
        if code != 0:
            self.state["deploy_exit"] = code
            raise Refused(f"tools/release/release.py exited {code}: the release stays out of stable and is not marked Latest (see the state file of {sha})")

    def fleet(self):
        sha = self.state["sha"]
        rc, fleet = self.run_(["gh", "variable", "get", "PAPERBOAT_FLEET", "--repo", self.repo], None, 60)
        if rc != 0 or not fleet.strip():
            raise Refused("the repository variable PAPERBOAT_FLEET is not set (tools/release/check_fleet_deployed.py)")
        rc, text = self.run_([sys.executable, str(self.root / "tools/release/check_fleet_deployed.py"), "--release", sha, "--fleet", fleet.strip(), "--attempts", "20", "--interval", "30"], None, 3600)
        self.say(text.strip()[-800:])
        if rc != 0:
            raise Refused("the fleet does not run this release yet; nothing is published")

    def next_channel(self):
        self.dispatch_publish("next", "next")

    def publish(self):
        self.dispatch_publish("stable", "publish")

    def dispatch_publish(self, channel, key):
        """Dispatches release.yml's publish run for channel and waits for it; its run is kept under key_after/key_run."""
        v, run = self.v, self.state["run"]
        draft = self.gh("release", "view", v, "--repo", self.repo, "--json", "isDraft", "--jq", ".isDraft", what=f"reading the draft release {v} (the tag run's draft-release job creates it)")
        if draft == "true":  # public, not Latest: the TUF metadata must go live before Latest moves (release.yml release-publication)
            self.gh("release", "edit", v, "--repo", self.repo, "--draft=false", "--latest=false")
        if self.state.get(f"{key}_after") is None:
            # The newest dispatch run of release.yml before ours: the publish run is the first one numbered above it.
            newest = self.gh("run", "list", "--repo", self.repo, "--workflow", "release.yml", "--event", "workflow_dispatch", "--limit", "20", "--json", "databaseId",
                             "--jq", "[.[].databaseId] | max // 0")
            self.state[f"{key}_after"] = int(newest or 0)
            try:
                self.gh("workflow", "run", "release.yml", "--repo", self.repo, "--ref", "main", "-f", "action=release", "-f", f"release_tag={v}", "-f", f"qualification_run={run}", "-f", f"channel={channel}")
            except Refused:
                self.state.pop(f"{key}_after")  # nothing was dispatched: the next run dispatches
                raise
            self.save()
        after = self.state[f"{key}_after"]
        publish = ""
        for _ in range(60):
            publish = self.gh("run", "list", "--repo", self.repo, "--workflow", "release.yml", "--event", "workflow_dispatch", "--limit", "20", "--json", "databaseId,displayTitle",
                              "--jq", f'[.[] | select(.databaseId > {after}) | select(.displayTitle == "Release {v}")] | sort_by(.databaseId) | first | .databaseId // empty')
            if publish:
                break
            self.sleep(10)
        if not publish:
            raise Refused(f"the {channel} publish run did not appear; dispatch it again: "
                          f"gh workflow run release.yml --ref main -f action=release -f release_tag={v} -f qualification_run={run} -f channel={channel}")
        self.state[f"{key}_run"] = publish
        self.save()
        while True:
            status = self.gh("run", "view", publish, "--repo", self.repo, "--json", "status,conclusion", "--jq", '.status + ":" + .conclusion')
            if status.startswith("completed"):
                break
            self.sleep(60)
        if status != "completed:success":
            self.state.pop(f"{key}_after", None)  # the next run of this command dispatches a fresh publish run (idempotent)
            raise Refused(f"the {channel} publish run {publish} is {status}; run this command again to retry it")

    def go(self):
        """0 done; tools/release/release.py's code when it is red; 3 when refused before the deploy; 1 when a later phase is red."""
        self.repo = self.gh("repo", "view", "--json", "nameWithOwner", "-q", ".nameWithOwner")
        self.git("fetch", "-q", "origin", "main", "--tags", what="fetching origin/main")
        head = self.git("rev-parse", "origin/main")
        if self.state["phases"].get("tag") != "ok":
            if self.state.get("sha") != head:
                self.state = {"version": self.v, "phases": {}, "sha": head}  # main moved before the tag: everything is checked again
            if self.git("rev-parse", "HEAD") != head:
                self.say(f"refused: this checkout is not at origin/main ({head[:12]}); git checkout it first; nothing was changed")
                return 3
        for phase in PHASES:
            if self.state["phases"].get(phase) == "ok":
                continue
            self.say(f"== {phase}")
            try:
                getattr(self, {"deploy": "deploy_phase", "next": "next_channel"}.get(phase, phase))()
            except Refused as refused:
                self.say(f"RED at {phase}: {refused}")
                self.state["phases"][phase] = f"red: {str(refused)[:300]}"
                self.save()
                if phase == "deploy":
                    return self.state.get("deploy_exit", 1)
                return 3 if phase in ("ci", "tag") else 1
            self.state["phases"][phase] = "ok"
            self.save()
        self.say(f"release {self.v} done: deployed and published")
        return 0
