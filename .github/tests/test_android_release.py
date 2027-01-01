"""The release's Android APK: signed with our key only, never published without it, and with a rising version code."""
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
TOOL = ROOT / "app" / "tools"
SECRETS = ("PAPERBOAT_ANDROID_KEYSTORE", "PAPERBOAT_ANDROID_KEYSTORE_PASSWORD")


def code(version):
    return subprocess.run([TOOL / "version-code.sh", version], capture_output=True, text=True, timeout=30)


class AndroidRelease(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.jobs = yaml.safe_load((ROOT / ".github/workflows/release.yml").read_text())["jobs"]

    def test_the_version_code_rises_with_every_release_and_fits_android(self):
        versions = ["2026.12.22.3", "2026.12.22.9", "2026.12.22.10", "2026.12.22.999", "2026.12.23.0", "2027.01.01.0", "2099.12.31.999"]
        codes = [int(code(v).stdout) for v in versions]
        self.assertEqual(codes[0], 261222003)
        self.assertEqual(codes, sorted(set(codes)))
        self.assertLess(codes[-1], 2100000000)
        for refused in ("2026.12.22.1000", "2026.13.01.0", "dev-abc", ""):
            self.assertNotEqual(code(refused).returncode, 0, refused)

    def test_signing_fails_without_the_key(self):
        with tempfile.TemporaryDirectory() as temporary:
            out = Path(temporary) / "app-release.apk"
            for missing in SECRETS:
                environment = {**os.environ, **{name: "x" for name in SECRETS}, missing: ""}
                result = subprocess.run([TOOL / "sign-apk.sh", __file__, out, "2026.12.22.3"], env=environment,
                                        capture_output=True, text=True, timeout=30)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(f"{missing} is not set", result.stderr)
                self.assertFalse(out.exists())

    def test_a_release_is_built_with_the_default_local_access_domain(self):
        step = next(s for s in self.jobs["android-apk"]["steps"] if s.get("uses", "").endswith("actions/android-apk"))
        self.assertEqual(step["with"]["local-access-domain"], "${{ needs.release-authority.outputs.local_access_domain }}")
        for domain in ("", "not a name", "nodots"):
            result = subprocess.run([TOOL / "build-core.sh"], capture_output=True, text=True, timeout=30,
                                    env={**os.environ, "PAPERBOAT_RELEASE": "2026.12.22.3", "PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN": domain})
            self.assertNotEqual(result.returncode, 0, domain)
            self.assertIn("PAPERBOAT_DEFAULT_LOCAL_ACCESS_DOMAIN is required", result.stderr)

    def test_only_the_signing_job_reads_the_key(self):
        readers = {path.name + ":" + name for path in (ROOT / ".github/workflows").glob("*.yml")
                   for name, job in yaml.safe_load(path.read_text())["jobs"].items() if "PAPERBOAT_ANDROID_KEYSTORE" in str(job)}
        self.assertEqual(readers, {"release.yml:android-sign"})
        self.assertEqual(self.jobs["android-sign"]["environment"], "paperboat-tuf-published")
        self.assertNotIn("environment", self.jobs["android-apk"], "the Gradle build must not reach the release secrets")

    def test_the_signed_apk_is_a_release_asset_with_its_checksum(self):
        self.assertIn("android-sign", self.jobs["draft-release"]["needs"])
        self.assertIn(self.jobs["android-sign"]["name"], str(self.jobs["release-authority"]))
        for name in ("draft-release", "release-publication"):
            steps = self.jobs[name]["steps"]
            self.assertTrue(any(s.get("with", {}).get("name") == "paperboat-candidate-android" for s in steps), name)
            sign = next(s["run"] for s in steps if s.get("name") == "Sign SHA256SUMS with the release key")
            self.assertEqual(sign, "bash ../tools/release/sign-checksums.sh")
            sign = (ROOT / "tools/release/sign-checksums.sh").read_text()
            sign = sign.replace("sh tools/sign-release-assets.sh", "sh cli/tools/sign-release-assets.sh")
            for installer in ("install.sh", "install.ps1"):
                sign = sign.replace(f" tools/{installer}", f" installers/{installer}")
            sign = sign.replace("../helper/", "helper/")
            with self.subTest(job=name), tempfile.TemporaryDirectory() as temporary:
                work = Path(temporary)
                for folder, files in {"candidate-artifacts": ["pb-linux-amd64", "pb-linux-arm64", "pb-darwin-arm64", "pb-windows-amd64.exe",
                                                             "pb-windows-arm64.exe"], "candidate-android": ["app-release.apk"]}.items():
                    (work / folder).mkdir()
                    for file in files:
                        (work / folder / file).write_text(file)
                for folder in ("cli/tools", "helper/deploy", "installers"):
                    (work / folder).mkdir(parents=True)
                (work / "cli/tools/sign-release-assets.sh").write_bytes((ROOT / "cli/tools/sign-release-assets.sh").read_bytes())
                key = work / "key"
                subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key], check=True, timeout=30)
                public = " ".join((work / "key.pub").read_text().split()[:2])
                for installer in ("installers/install.sh", "installers/install.ps1", "helper/deploy/install.sh"):
                    (work / installer).write_text(f'paperboat-release namespaces="paperboat-release" {public}\n')
                result = subprocess.run(["bash", "-c", sign], cwd=work, capture_output=True, text=True, timeout=30,
                                        env={**os.environ, "RUNNER_TEMP": str(work), "RELEASE_VERSION": "2026.12.22.3",
                                             "PAPERBOAT_RELEASE_SIGNING_KEY": key.read_text()})
                self.assertEqual(result.returncode, 0, result.stderr)
                sums = work / "release-sums"
                listed = [line.split()[1] for line in (sums / "SHA256SUMS").read_text().splitlines()[1:]]
                self.assertIn("app-release.apk", listed)
                self.assertEqual({p.name for p in sums.iterdir()}, {"app-release.apk", "SHA256SUMS", "SHA256SUMS.sig", "install.sh",
                                                                  "install.ps1", "selfhost-install.sh"})


if __name__ == "__main__":
    unittest.main()
