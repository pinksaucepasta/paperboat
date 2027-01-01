"""Guard the public image action inputs consumed by the runtime build."""
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]


class ServiceImageContractTest(unittest.TestCase):
    def test_each_image_receives_its_reporting_identity_and_source_revision(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        job = workflow["jobs"]["service-containers"]
        matrix = job["strategy"]["matrix"]["include"]
        expected = {"server": None, "server-ee": "SENTRY_DSN_SERVER", "relay": "SENTRY_DSN_RELAY",
                    "edge": "SENTRY_DSN_EDGE", "console": None, "admin": None}
        self.assertEqual({row["service"]: row.get("sentry_variable") for row in matrix}, expected)
        # One Dockerfile, two server images; the public one is never built with server/ee.
        self.assertEqual({row["service"]: (row.get("edition"), row["dockerfile"]) for row in matrix if "server" in row["service"]},
                         {"server": ("core", "server/deploy/Dockerfile"), "server-ee": ("ee", "server/deploy/Dockerfile")})
        build = next(step for step in job["steps"]
                     if step.get("uses", "").startswith("docker/build-push-action@"))
        self.assertEqual(build["with"]["tags"],
                         "ghcr.io/${{ github.repository }}/${{ matrix.service }}:${{ inputs.release_tag || github.ref_name }}")
        arguments = dict(line.split("=", 1) for line in build["with"]["build-args"].splitlines())
        self.assertEqual(arguments["PAPERBOAT_SENTRY_DSN"], "${{ vars[matrix.sentry_variable] }}")
        self.assertEqual(arguments["PAPERBOAT_EDITION"], "${{ matrix.edition }}")
        self.assertEqual(arguments["PAPERBOAT_VERSION"], "${{ inputs.release_tag || github.ref_name }}")
        # A server built without it does not start in production; the release checks it before anything is built.
        self.assertEqual(arguments["PAPERBOAT_DEFAULT_RELEASE_BASE_URL"], "${{ needs.release-authority.outputs.release_base_url }}")
        self.assertEqual(arguments["PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN"], "${{ needs.release-authority.outputs.local_access_domain }}")
        self.assertEqual(arguments["PAPERBOAT_DEFAULT_SSH_ENDINGS"], "${{ needs.release-authority.outputs.ssh_endings }}")
        authority = workflow["jobs"]["release-authority"]
        self.assertEqual(authority["outputs"]["ssh_endings"], "${{ steps.endpoints.outputs.ssh_endings }}")
        self.assertEqual(authority["outputs"]["local_access_domain"], "${{ steps.endpoints.outputs.local_access_domain }}")
        self.assertEqual(authority["outputs"]["release_base_url"], "${{ steps.endpoints.outputs.release_base_url }}")
        endpoints = next(step["run"] for step in authority["steps"] if step.get("id") == "endpoints")
        values = {"SERVER_URL": "https://api.example.test", "RELEASE_URL": "https://get.example.test/tuf", "RELEASE_HOST": "host.example.test",
                  "LOCAL_ACCESS_DOMAIN": "local.example.test", "SSH_ENDINGS": "box.example.test,exampleboat"}

        def check(env):  # the step as the job runs it, its outputs returned as stdout
            with tempfile.NamedTemporaryFile("r") as output:
                done = subprocess.run(["bash", "-c", endpoints], cwd=ROOT / "cli", capture_output=True, text=True,
                                      env=dict(os.environ, **env, GITHUB_OUTPUT=output.name))
                done.stdout = output.read()
                return done

        self.assertIn("release_base_url=https://get.example.test\n", check(values).stdout)
        self.assertIn("local_access_domain=local.example.test\n", check(values).stdout)
        self.assertIn("ssh_endings=box.example.test,exampleboat\n", check(values).stdout)
        for refused in ("", "box.example.test exampleboat", "box.example.test,"):
            self.assertIn("PAPERBOAT_DEFAULT_SSH_ENDINGS is required", check({**values, "SSH_ENDINGS": refused}).stderr)
        for refused in ("", "https://local.example.test", "local"):
            self.assertIn("PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN is required", check({**values, "LOCAL_ACCESS_DOMAIN": refused}).stderr)
        self.assertIn("PAPERBOAT_DEFAULT_RELEASE_URL is required", check({**values, "RELEASE_URL": ""}).stderr)
        self.assertIn("org.opencontainers.image.revision=${{ steps.source.outputs.sha }}",
                      build["with"]["labels"].splitlines())
        source = next(step for step in job["steps"] if step.get("id") == "source")
        self.assertIn('test "$(git rev-parse HEAD)" = "$source_sha"', source["run"])
        self.assertIn('printf \'sha=%s\\n\' "$source_sha" >> "$GITHUB_OUTPUT"', source["run"])

    def test_the_error_trackers_address_may_name_a_port(self):
        check = ROOT / "tools/release/check-image-args.sh"
        good = {"PAPERBOAT_VERSION": "2027.01.02.0", "PAPERBOAT_COMMIT": "a" * 40}
        for service, arguments in (("server", " '[0-9]+'"), ("relay", ""), ("edge", "")):
            self.assertIn("sh ../tools/release/check-image-args.sh" + arguments + " ", (ROOT / service / "deploy/Dockerfile").read_text())
            run = lambda dsn: subprocess.run(["sh", str(check), *([arguments.strip(" '")] if arguments else [])],
                                             env={**good, "PAPERBOAT_SENTRY_DSN": dsn, "PATH": "/usr/bin:/bin"}, capture_output=True).returncode
            self.assertEqual(run("https://0a1b@errors.example.test:8443/1"), 0, service)
            self.assertEqual(run(""), 0, service)
            self.assertNotEqual(run("http://0a1b@errors.example.test/1"), 0, service)
            self.assertNotEqual(run("https://0a1b@errors.example.test/1 -X"), 0, service)
        for name in good:
            self.assertNotEqual(subprocess.run(["sh", str(check)], env={**good, name: "", "PATH": "/usr/bin:/bin"}, capture_output=True).returncode, 0, name)

    def test_images_build_on_the_tag_and_the_cli_publishes_only_from_the_publish_run_after_the_fleet_check(self):
        release = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        jobs = release["jobs"]
        images, public, selfhost = jobs["service-containers"], jobs["service-containers-public"], jobs["selfhost-release"]
        gate, publication = jobs["fleet-deployed"], jobs["release-publication"]
        # tag -> images -> (tools/release/release.py) -> publish run: the images wait for nothing but the source check.
        self.assertEqual(images["needs"], "release-authority")
        self.assertIn("github.event_name == 'push'", images["if"])
        self.assertEqual(images["permissions"]["packages"], "write")
        self.assertEqual(public["needs"], ["release-authority", "service-containers"])
        # Only the CLI publication (and the self-host TUF/release assets after it) waits for the deployed fleet, and only
        # in the dispatched publish run: a tag push never publishes and no job waits for a deploy.
        self.assertTrue(any("check_fleet_deployed.py" in step.get("run", "") for step in gate["steps"]))
        self.assertFalse(any("check_fleet_deployed.py" in step.get("run", "")
                             for step in jobs["release-authority"]["steps"]))
        self.assertIn("workflow_dispatch", gate["if"])
        self.assertIn("fleet-deployed", publication["needs"])
        self.assertIn("needs.fleet-deployed.result == 'success'", publication["if"])
        self.assertIn("github.event_name == 'workflow_dispatch'", publication["if"])
        self.assertNotIn("deploy", jobs)  # no GitHub job connects to our hosts
        # The draft release exists only when every check of the tag run is green; nothing in the tag run publishes.
        draft = jobs["draft-release"]
        for needed in ("ci-gate", "rehearsal", "skew", "linux-amd64", "darwin-arm64", "service-containers", "service-containers-public"):
            self.assertIn(needed, draft["needs"])
        self.assertIn("github.event_name == 'push'", draft["if"])
        self.assertIn("workflow_dispatch", publication["if"])
        self.assertIn("Create the draft release from the qualified products", str(jobs["release-authority"]["steps"]))
        for build in ("linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64", "darwin-arm64"):
            self.assertNotIn("fleet-deployed", jobs[build]["needs"])
        self.assertEqual(selfhost["needs"], ["release-authority", "release-publication", "service-containers-public"])
        self.assertEqual(selfhost["permissions"]["contents"], "write")
        # One workflow now: the jobs run in the release's group, and none of them is a call into another workflow.
        for job in (images, public, selfhost, gate):
            self.assertNotIn("uses", job)
        # The images are pulled without credentials: no login step in the check, and its failure message names the visibility setting.
        self.assertFalse(any("login" in step.get("uses", "") for step in public["steps"]))
        checked = re.search(r"for service in ([a-z -]+); do", public["steps"][0]["run"]).group(1).split()
        self.assertEqual(set(checked), {row["service"] for row in images["strategy"]["matrix"]["include"]} - {"server-ee"})
        # The private server-ee is listed by digest with a registry login.
        self.assertEqual(selfhost["permissions"]["packages"], "read")
        self.assertTrue(any(step.get("uses", "").startswith("docker/login-action@") for step in selfhost["steps"]))
        self.assertIn("visibility", public["steps"][0]["run"])
        # Only the release path starts them: the manual run console-build skips release-authority.
        authority = release["jobs"]["release-authority"]["if"]
        self.assertIn("github.event_name == 'push'", authority)
        self.assertIn("inputs.action == 'release'", authority)
        self.assertEqual(release[True]["workflow_dispatch"]["inputs"]["action"]["default"], "release")
        console = release["jobs"]["console-build"]
        self.assertIn("inputs.action ==", console["if"])
        self.assertNotIn("release-authority", str(console.get("needs", "")))

    def test_the_signed_package_names_the_digests_the_tag_run_pushed(self):
        jobs = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())["jobs"]
        steps = jobs["service-containers"]["steps"]
        build = next(step for step in steps if step.get("uses", "").startswith("docker/build-push-action@"))
        keep = next(step for step in steps if "DIGEST" in step.get("env", {}))
        self.assertEqual(keep["env"]["DIGEST"], "${{ steps.%s.outputs.digest }}" % build["id"])
        publish = jobs["selfhost-release"]["steps"]
        download = next(step for step in publish if step.get("uses", "").startswith("actions/download-artifact@"))
        self.assertEqual(download["with"]["run-id"], "${{ needs.release-authority.outputs.artifact_run_id }}")
        # No image of a published package is looked up or named by its tag alone.
        script = "\n".join(step.get("run", "") for step in publish)
        references = re.findall(r"ghcr\.io/\$GITHUB_REPOSITORY/[^\s\"]+", script)
        self.assertTrue(references)
        listed = re.search(r"for service in ([a-z -]+); do", script).group(1).split()
        self.assertEqual(set(listed), {row["service"] for row in jobs["service-containers"]["strategy"]["matrix"]["include"]})
        for reference in references:
            self.assertTrue(reference.endswith("@$digest"), reference)

    def test_the_publish_run_requires_only_job_names_the_tag_run_has(self):
        # 2026.12.17.1: a renamed image job left the publish run requiring a job no tag run has, so publish always failed.
        release = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        names = set()
        for job in release["jobs"].values():
            name = job.get("name", "")
            rows = job.get("strategy", {}).get("matrix", {}).get("include", [])
            if "${{ matrix.service }}" in name:
                names |= {name.replace("${{ matrix.service }}", row["service"]) for row in rows}
            else:
                names.add(name)
        source = next(step for step in release["jobs"]["release-authority"]["steps"] if step.get("id") == "source")
        block = source["run"].split("expected = {", 1)[1].split("}", 1)[0]
        required = set(re.findall(r"'([^']+)'|\"([^\"]+)\"", block))
        required = {single or double for single, double in required}
        self.assertEqual(len(required), 18)
        self.assertEqual(required - names, set())


if __name__ == "__main__":
    unittest.main()
