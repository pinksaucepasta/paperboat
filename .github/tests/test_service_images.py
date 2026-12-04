"""Guard the public image action inputs consumed by the runtime build."""
from pathlib import Path
import unittest

import yaml

ROOT = Path(__file__).resolve().parents[2]


class ServiceImageContractTest(unittest.TestCase):
    def test_each_image_receives_its_reporting_identity_and_source_revision(self):
        workflow = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        job = workflow["jobs"]["service-containers"]
        matrix = job["strategy"]["matrix"]["include"]
        expected = {"server": "SENTRY_DSN_SERVER", "relay": "SENTRY_DSN_RELAY",
                    "edge": "SENTRY_DSN_EDGE"}
        self.assertEqual({row["service"]: row.get("sentry_variable") for row in matrix}, expected)
        build = next(step for step in job["steps"]
                     if step.get("uses", "").startswith("docker/build-push-action@"))
        self.assertEqual(build["with"]["tags"],
                         "ghcr.io/${{ github.repository }}/${{ matrix.service }}:${{ inputs.release_tag || github.ref_name }}")
        arguments = dict(line.split("=", 1) for line in build["with"]["build-args"].splitlines())
        self.assertEqual(arguments["PAPERBOAT_SENTRY_DSN"], "${{ vars[matrix.sentry_variable] }}")
        self.assertEqual(arguments["PAPERBOAT_VERSION"], "${{ inputs.release_tag || github.ref_name }}")
        self.assertIn("org.opencontainers.image.revision=${{ steps.source.outputs.sha }}",
                      build["with"]["labels"].splitlines())
        source = next(step for step in job["steps"] if step.get("id") == "source")
        self.assertIn('test "$(git rev-parse HEAD)" = "$source_sha"', source["run"])
        self.assertIn('printf \'sha=%s\\n\' "$source_sha" >> "$GITHUB_OUTPUT"', source["run"])

    def test_every_release_publishes_images_then_selfhost_packages(self):
        release = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())
        images = release["jobs"]["service-containers"]
        public = release["jobs"]["service-containers-public"]
        selfhost = release["jobs"]["selfhost-release"]
        self.assertEqual(images["needs"], "release-publication")
        self.assertEqual(images["permissions"]["packages"], "write")
        self.assertEqual(public["needs"], "service-containers")
        self.assertEqual(selfhost["needs"], ["service-containers", "service-containers-public"])
        self.assertEqual(selfhost["permissions"]["contents"], "write")
        # One workflow now: the jobs run in the release's group, and none of them is a call into another workflow.
        for job in (images, public, selfhost):
            self.assertNotIn("uses", job)
        # The images are pulled without credentials: no login step in the check, and its failure message names the visibility setting.
        self.assertFalse(any("login" in step.get("uses", "") for step in public["steps"]))
        self.assertIn("visibility", public["steps"][0]["run"])
        # Only the release path starts them: the manual runs (action console-build, quick-update, final-recheck) skip release-authority.
        authority = release["jobs"]["release-authority"]["if"]
        self.assertIn("github.event_name == 'push'", authority)
        self.assertIn("inputs.action == 'release'", authority)
        self.assertEqual(release[True]["workflow_dispatch"]["inputs"]["action"]["default"], "release")
        for name in ("console-build", "quick-update-plan", "final-recheck-plan"):
            self.assertIn("inputs.action ==", release["jobs"][name]["if"])
            self.assertNotIn("release-authority", str(release["jobs"][name].get("needs", "")))


if __name__ == "__main__":
    unittest.main()
