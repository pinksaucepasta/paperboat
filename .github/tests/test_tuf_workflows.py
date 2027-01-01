"""Verify workflow secret wiring against the actual single-key TUF publisher."""
import base64
import hashlib
import json
from pathlib import Path
import os
import re
import subprocess
import sys
import tempfile
import textwrap
import unittest

from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey
import yaml

ROOT = Path(__file__).resolve().parents[2]


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":")).encode()


class TUFWorkflowSignerTest(unittest.TestCase):
    def assert_empty_origin_preflight(self, directory, publication):
        origin = directory / "origin"
        (origin / "current").mkdir(parents=True)
        (origin / "staging").mkdir()
        binaries = directory / "preflight-bin"
        binaries.mkdir()
        ssh = binaries / "ssh"
        ssh.write_text("#!/usr/bin/env python3\nimport os,sys,subprocess\n"
                       "body=sys.stdin.read().replace('/opt/paperboat/releases',os.environ['FIXTURE_ORIGIN'])\n"
                       "sys.exit(subprocess.run(['bash','-c',body]).returncode)\n")
        ssh.chmod(0o755)
        curl = binaries / "curl"
        curl.write_text("#!/bin/sh\nexit 77\n")
        curl.chmod(0o755)
        step = next(s for s in publication["jobs"]["release-authority"]["steps"]
                    if s.get("name") == "Verify production metadata origin is readable")
        environment = dict(os.environ, FIXTURE_ORIGIN=str(origin), RELEASE_HOST="origin.example.test",
                           RELEASE_URL="https://get.example.test/tuf", RUNNER_TEMP=str(directory),
                           PATH=str(binaries)+":"+os.environ["PATH"])
        result = subprocess.run(["bash", "-c", step["run"]], env=environment,
                                capture_output=True, timeout=20)
        self.assertEqual(result.returncode, 0, "empty protected origin cannot qualify its first release")
        (origin / "current/tuf").mkdir()
        result = subprocess.run(["bash", "-c", step["run"]], env=environment,
                                capture_output=True, timeout=20)
        self.assertNotEqual(result.returncode, 0, "partial TUF origin was treated as a fresh installation")

    def assert_empty_origin_initialization(self, directory, publication, root, secret):
        workspace = directory / "checkout"
        trusted = workspace / "shared/tufroot/trusted-root.json"
        trusted.parent.mkdir(parents=True)
        trusted.write_bytes(root.read_bytes())
        binaries = directory / "bin"
        binaries.mkdir()
        ssh = binaries / "ssh"
        step = next(s for s in publication["jobs"]["release-publication"]["steps"]
                    if s.get("name", "").startswith("Read and validate current production TUF"))
        for status, expected in [(42, 0), (255, 255)]:
            with self.subTest(origin_status=status):
                ssh.write_text(f"#!/bin/sh\nexit {status}\n")
                ssh.chmod(0o755)
                runner = directory / f"runner-{status}"
                runner.mkdir()
                environment = dict(os.environ, PAPERBOAT_TUF_CI="1", PAPERBOAT_TUF_ONLINE_KEY=secret,
                                   GITHUB_WORKSPACE=str(workspace), RUNNER_TEMP=str(runner),
                                   RELEASE_HOST="origin.example.test", PATH=str(binaries)+":"+os.environ["PATH"])
                result = subprocess.run(["bash", "-c", step["run"]], cwd=ROOT / "cli",
                                        env=environment, capture_output=True, timeout=60)
                self.assertEqual(result.returncode, expected,
                                 "first publication did not distinguish absent origin from SSH failure")
                metadata = runner / "tuf-candidate/metadata/root.json"
                self.assertEqual(metadata.is_file(), status == 42)

    def test_nothing_is_signed_before_an_anonymous_client_sees_the_release_public(self):
        publication = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        names = [s.get("name") for s in publication["jobs"]["release-publication"]["steps"]]
        public = names.index("Verify the release is public to an anonymous client before signing")
        self.assertLess(names.index("Publish release assets without changing Latest"), public)
        self.assertLess(public, names.index("Sign the five qualified release targets"))
        check = publication["jobs"]["release-publication"]["steps"][public]
        self.assertNotIn("env", check, "the public check must not read with a token, which also sees drafts")
        self.assertIn('"draft") is False', check["run"])
        self.assertIn("/releases/download/", check["run"])

    def test_skew_gate_is_on_by_default_and_off_only_by_the_prelaunch_variable(self):
        publication = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        step = next(s for s in publication["jobs"]["release-publication"]["steps"]
                    if s.get("name", "").startswith("Wait for the skew check"))
        self.assertEqual(step["env"]["SKEW_GATE"], "${{ vars.PAPERBOAT_SKEW_GATE }}")
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            gh = directory / "gh"
            gh.write_text("#!/bin/sh\necho failure\n")
            gh.chmod(0o755)
            summary = directory / "summary"
            for gate, status, text in [("off", 0, "skew gate off: pre-launch zero-compat"),
                                       ("on", 1, "The skew check is failure"),
                                       ("", 1, "The skew check is failure"),
                                       ("Off", 1, "must be unset, on or off")]:
                with self.subTest(gate=gate):
                    environment = dict(os.environ, PATH=str(directory)+":"+os.environ["PATH"], SKEW_GATE=gate,
                                       GITHUB_REPOSITORY="example/source", RELEASE_SOURCE_SHA="a"*40,
                                       GITHUB_STEP_SUMMARY=str(summary))
                    result = subprocess.run(["bash", "-c", step["run"]], env=environment,
                                            capture_output=True, timeout=30)
                    self.assertEqual(result.returncode, status)
                    self.assertIn(text, (result.stdout + result.stderr).decode())

    def test_release_gates_are_off_only_by_the_prelaunch_variable(self):
        jobs = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())["jobs"]
        for job, name in [("ci-gate", "The CI check of the commit"), ("rehearsal", "Already rehearsed on this commit?")]:
            step = next(s for s in jobs[job]["steps"] if s.get("name") == name)
            self.assertEqual(step["env"]["RELEASE_GATES"], "${{ vars.PAPERBOAT_RELEASE_GATES }}")
            for gate in ("off", "", "Off"):
                with self.subTest(job=job, gate=gate), tempfile.TemporaryDirectory() as temporary:
                    for tool in ("gh", "python3"):
                        (Path(temporary) / tool).write_text("#!/bin/sh\necho failure\n")
                        (Path(temporary) / tool).chmod(0o755)
                    output = Path(temporary) / "output"
                    result = subprocess.run(["bash", "-c", step["run"]], capture_output=True, timeout=30, text=True,
                                            env=dict(os.environ, PATH=temporary+":"+os.environ["PATH"], RELEASE_GATES=gate, GITHUB_OUTPUT=str(output),
                                                     GITHUB_REPOSITORY="example/source", SOURCE_SHA="a"*40))
                    if gate == "off":
                        self.assertEqual(result.returncode, 0, result.stderr)
                        self.assertIn("off", output.read_text() if job == "rehearsal" else result.stdout)
                    elif job == "ci-gate":
                        self.assertEqual(result.returncode, 1)
                    else:
                        self.assertIn("state=failure", output.read_text())
        for step in jobs["rehearsal"]["steps"][2:]:
            self.assertIn("steps.prior.outputs.state != 'off'", step["if"])

    def test_release_creation_uses_source_repository_and_verified_tag(self):
        publication = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        step = next(s for s in publication["jobs"]["release-publication"]["steps"]
                    if s.get("name") == "Create or resume the immutable GitHub release")
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            tag, source, repository = "2026.10.15.0", "a" * 40, "example/source"
            configured = publication["env"]["PAPERBOAT_GITHUB_REPOSITORY"]
            configured = configured.replace("${{ github.repository }}", repository)
            git = directory / "git"
            git.write_text(f"#!/bin/sh\nprintf '%s\\t%s\\n' '{source}' 'refs/tags/{tag}'\n")
            git.chmod(0o755)
            gh = directory / "gh"
            gh.write_text("#!/usr/bin/env python3\nimport json,os,sys\n"
                          "with open(os.environ['GH_CALLS'],'a') as f: f.write(json.dumps(sys.argv[1:])+'\\n')\n"
                          "sys.exit(1 if sys.argv[1:3]==['release','view'] else 0)\n")
            gh.chmod(0o755)
            calls = directory / "calls.jsonl"
            environment = dict(os.environ, PATH=str(directory)+":"+os.environ["PATH"],
                               RELEASE_VERSION=tag, RELEASE_SOURCE_SHA=source,
                               GITHUB_REPOSITORY=repository, PAPERBOAT_GITHUB_REPOSITORY=configured,
                               GH_CALLS=str(calls))
            result = subprocess.run(["bash", "-c", step["run"]], cwd=ROOT / "cli", env=environment,
                                    capture_output=True, timeout=10)
            self.assertEqual(result.returncode, 0, "qualified immutable tag cannot create its release")
            recorded = [json.loads(line) for line in calls.read_text().splitlines()]
            creation = next(args for args in recorded if args[:2] == ["release", "create"])
            self.assertEqual(creation[creation.index("--repo")+1], repository)
            self.assertIn("--verify-tag", creation)

    def test_launch_candidate_accepts_five_binaries_and_rejects_incomplete_or_extra_products(self):
        publication = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        step = next(s for s in publication["jobs"]["release-publication"]["steps"]
                    if s.get("name", "").startswith("Validate the exact"))
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            artifacts = directory / "candidate-artifacts"
            artifacts.mkdir()
            products = ["pb-linux-amd64", "pb-linux-arm64", "pb-darwin-arm64",
                        "pb-windows-amd64.exe", "pb-windows-arm64.exe"]
            for name in products:
                (artifacts / name).write_bytes(b"qualified product bytes")
            environment = dict(os.environ, RUNNER_TEMP=str(directory))
            def validate():
                return subprocess.run(["bash", "-c", step["run"]], cwd=ROOT / "cli", env=environment,
                                      capture_output=True, timeout=10).returncode
            self.assertEqual(validate(), 0, "release binaries cannot reach signing")
            (artifacts / products[0]).unlink()
            self.assertNotEqual(validate(), 0, "missing product accepted")
            (artifacts / products[0]).write_bytes(b"qualified product bytes")
            (artifacts / products[3]).unlink()
            self.assertNotEqual(validate(), 0, "missing Windows product accepted")
            (artifacts / products[3]).write_bytes(b"qualified product bytes")
            extra = artifacts / "pb-windows-amd64.msi"
            extra.write_bytes(b"unqualified product")
            self.assertNotEqual(validate(), 0, "unqualified extra product accepted")
            extra.unlink()
            (artifacts / products[1]).write_bytes(b"")
            self.assertNotEqual(validate(), 0, "empty product accepted")

    def test_the_second_release_reads_only_pbs_targets(self):
        """The signed list also holds self-host bundles and every kept version; the steps that compare pb's five assets skip both."""
        workflow = (ROOT / ".github/workflows/release.yml").read_text()
        steps = {tag: textwrap.dedent("          " + re.search(rf"<<'{tag}'[^\n]*\n\s*(.*?)\n\s*{tag}\n", workflow, re.S).group(1)) for tag in ("PYCOMMITTED", "PYPUBLISHED")}
        names = ["pb-darwin-arm64", "pb-linux-amd64", "pb-linux-arm64", "pb-windows-amd64.exe", "pb-windows-arm64.exe"]
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / "assets").mkdir()
            (root / "manifest.json").write_text("{}")
            for name in names:
                (root / "assets" / name).write_text(name)
            digest = lambda text: {"sha256": hashlib.sha256(text.encode()).hexdigest()}
            targets = {name: {"custom": {"version": "2026.12.23.1", "asset_name": name, "repository": "example/paperboat"}, "hashes": digest(name), "length": len(name)} for name in names}
            for other in ("selfhost/2026.12.22.1/paperboat-selfhost-linux-amd64.tar.gz", "next/selfhost/2026.12.23.1/paperboat-selfhost-linux-amd64.tar.gz", "versions/2026.12.22.1.json"):
                targets[other] = {"custom": {"repository": "example/paperboat"}, "hashes": digest(other), "length": 1}
            (root / "targets.json").write_text(json.dumps({"signed": {"targets": targets}}))

            def run(tag, version):
                env = {**os.environ, "RELEASE_VERSION": version, "RELEASE_CHANNEL": "stable", "PAPERBOAT_GITHUB_REPOSITORY": "example/paperboat", "SUPERVISOR_MAINTENANCE": "false"}
                done = subprocess.run([sys.executable, "-c", steps[tag], root / "targets.json", root / "assets", root / "manifest.json"], env=env, capture_output=True, text=True)
                self.assertEqual(done.returncode, 0, done.stderr)
                return done.stdout
            self.assertIn("already_published=false", run("PYCOMMITTED", "2026.12.24.1"))
            self.assertEqual(run("PYPUBLISHED", "2026.12.23.1").count("matches its signed TUF target"), 5)

    def test_release_workflow_builds_unsigned_windows_products_with_native_evidence(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        for architecture in ("amd64", "arm64"):
            job = workflow["jobs"]["windows-" + architecture]
            self.assertIn(job["runs-on"], ("windows-2025", "windows-11-arm"))
            self.assertTrue(any("windows-" + architecture + "-native-qualification.json" in str(step.get("with", {}).get("path", "")) for step in job["steps"]))
            self.assertIn("windows-" + architecture, workflow["jobs"]["release-publication"]["needs"])
            self.assertTrue(any("TestInstallPowerShellConfirmsTheResetWithTheHostNamePbReads" in str(step.get("run", "")) for step in job["steps"]))
            # 2026.11.10.0: the Windows builds baked in the /tuf URL, the code appends /tuf itself (as for the Unix builds,
            # which bake in the server origin): pairing asked https://<host>/tuf/tuf/metadata and got 404.
            # The build is cli/tools/package-smoke.ps1, the script test.yml runs on every commit; the release hands it the server origin.
            self.assertTrue(any("package-smoke.ps1 -Arch " + architecture in str(step.get("run", "")) and "-ServerUrl $env:DEFAULT_SERVER_URL" in str(step.get("run", ""))
                                for step in job["steps"]))
            self.assertIn("buildinfo.DefaultReleaseURL=$ServerUrl", (ROOT / "cli/tools/package-smoke.ps1").read_text())
            self.assertNotIn("DEFAULT_RELEASE_URL", str(job))
            self.assertTrue(any("update bundle --output" in str(step.get("run", "")) for step in job["steps"]))
        self.assertIn('release_url="$server_url"', (ROOT / "cli/tools/build-release-asset.sh").read_text())

    # A refresh that demands another number of targets than the release publishes fails ("invalid release identity").
    def test_refresh_expects_the_number_of_targets_the_release_publishes(self):
        count = "len(targets) != 5"
        for name in ("release.yml", "tuf-refresh.yml"):
            self.assertIn(count, (ROOT / ".github/workflows" / name).read_text(), name)

    # Every release adds versions/<version>.json for pbh: counted as a pb target, it stopped the renewal of the signatures.
    def test_refresh_and_rollout_read_only_pbs_targets(self):
        targets = {f"pb-{number}": {"custom": {"version": "2026.12.25.1"}} for number in range(5)}
        targets |= {name: {"custom": {}} for name in ("versions/2026.12.25.1.json", "selfhost/2026.12.25.1/bundle.tar.gz",
                                                      "next/selfhost/2026.12.26.1/bundle.tar.gz", "next/pb-0")}
        for name in ("tuf-refresh", "tuf-rollout"):
            workflow = (ROOT / f".github/workflows/{name}.yml").read_text()
            script = re.search(r"release_version=\$\(python3 - \S+ <<'PY'\n(.*?)\n *PY\n", workflow, re.S)
            self.assertIsNotNone(script, name)
            with tempfile.TemporaryDirectory() as directory:
                path = Path(directory) / "targets.json"
                path.write_text(json.dumps({"signed": {"targets": targets}}))
                result = subprocess.run([sys.executable, "-", str(path)], input=textwrap.dedent(script.group(1)), capture_output=True, text=True, timeout=20)
            self.assertEqual((result.returncode, result.stdout.strip()), (0, "2026.12.25.1"), f"{name}: {result.stderr}")

    def test_publication_and_refresh_authorize_the_configured_online_secret(self):
        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            tool = directory / "publisher"
            built = subprocess.run(["go", "build", "-o", str(tool), "./cli/tools/tuf-repository"],
                                   cwd=ROOT, capture_output=True, text=True, timeout=120)
            self.assertEqual(built.returncode, 0, built.stderr)
            offline, online = Ed25519PrivateKey.generate(), Ed25519PrivateKey.generate()
            keys = {}
            ids = []
            for private in [offline, online]:
                public = private.public_key().public_bytes(serialization.Encoding.Raw,
                                                          serialization.PublicFormat.Raw)
                key = {"keytype": "ed25519", "scheme": "ed25519", "keyval": {"public": public.hex()}}
                identity = hashlib.sha256(canonical(key)).hexdigest()
                keys[identity] = key
                ids.append(identity)
            signed = {"_type": "root", "spec_version": "1.0.31", "version": 1,
                      "expires": "2099-01-01T00:00:00Z", "consistent_snapshot": True,
                      "keys": keys, "roles": {role: {"keyids": [ids[0 if role == "root" else 1]],
                                                      "threshold": 1}
                                              for role in ["root", "targets", "snapshot", "timestamp"]}}
            root = directory / "root.json"
            root.write_bytes(canonical({"signed": signed, "signatures": [
                {"keyid": ids[0], "sig": offline.sign(canonical(signed)).hex()}]}))
            seed = online.private_bytes(serialization.Encoding.Raw, serialization.PrivateFormat.Raw,
                                        serialization.NoEncryption())
            secret = base64.b64encode(seed).decode().rstrip("=")
            publication = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
            refresh = yaml.safe_load((ROOT / ".github/workflows/tuf-refresh.yml").read_text())
            job = publication["jobs"]["release-publication"]
            contexts = [("publication", job.get("env", {}))]
            job = refresh["jobs"]["refresh"]
            for step in job["steps"]:
                if "go run ./tools/tuf-repository" in step.get("run", ""):
                    contexts.append((step["name"], job.get("env", {}) | step.get("env", {})))
            for index, (name, configured) in enumerate(contexts):
                with self.subTest(workflow=name):
                    environment = {k: v for k, v in os.environ.items()
                                   if not k.startswith("PAPERBOAT_TUF_")}
                    for key, value in configured.items():
                        if value == "${{ secrets.PAPERBOAT_TUF_ONLINE_KEY }}":
                            environment[key] = secret
                        elif isinstance(value, str) and "${{" not in value:
                            environment[key] = value
                    repository = directory / str(index)
                    result = subprocess.run([str(tool), "init", "-repository", str(repository),
                                             "-trusted-root", str(root)], env=environment,
                                            capture_output=True, timeout=20)
                    self.assertEqual(result.returncode, 0,
                                     "workflow cannot initialize with its authorized online secret")
                    result = subprocess.run([str(tool), "validate-signers", "-repository", str(repository),
                                             "-trusted-root", str(root)], env=environment,
                                            capture_output=True, timeout=20)
                    self.assertEqual(result.returncode, 0, "workflow signer does not match offline root")
            self.assert_empty_origin_initialization(directory, publication, root, secret)
            self.assert_empty_origin_preflight(directory, publication)


if __name__ == "__main__":
    unittest.main()
