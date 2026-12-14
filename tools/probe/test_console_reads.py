#!/usr/bin/env python3
"""console_reads.py finds the sign-in where the one-service pb keeps it (system state's user/config), not only in $HOME."""
import json, os, subprocess, sys, tempfile, unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "console_reads.py"


class Credential(unittest.TestCase):
    def run_script(self, system, home):
        env = {"PATH": os.environ["PATH"], "HOME": home, "PROBE_PB_CONFIG_DIR": system}
        done = subprocess.run([sys.executable, "-I", str(SCRIPT)], env=env, capture_output=True, text=True)
        return done.stderr + done.stdout

    def store(self, root, directory, issuer):
        (directory / "profiles").mkdir(parents=True)
        (directory / "secrets").mkdir()
        (directory / "profiles" / "p.json").write_text(json.dumps(
            {"issuer": issuer, "access_secret_ref": "ref", "updated_at": "2026-12-14T00:00:00Z"}))
        (directory / "secrets" / "ref.secret").write_text("tokenfixture")

    def test_profile_named_by_the_system_credentials_location_is_found(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            config, home = root / "system-config", root / "home"
            home.mkdir()
            config.mkdir()
            self.store(root, config / "credentials", "http://example.test")  # reaches the HTTPS check: profile and token were read
            (config / "credentials-location.json").write_text(json.dumps({"version": 1, "profile_dir": str(config / "credentials")}))
            out = self.run_script(str(config), str(home))
            self.assertIn("not HTTPS", out)
            self.assertNotIn("tokenfixture", out)

    def test_no_profile_anywhere_says_so(self):
        with tempfile.TemporaryDirectory() as tmp:
            out = self.run_script(str(Path(tmp) / "none"), tmp)
            self.assertIn("this machine has no sign-in profile", out)

    def test_user_mode_profile_under_home_is_still_found(self):
        with tempfile.TemporaryDirectory() as tmp:
            home = Path(tmp)
            self.store(home, home / ".config/paperboat/credentials", "http://example.test")
            out = self.run_script(str(home / "none"), str(home))
            self.assertIn("not HTTPS", out)


if __name__ == "__main__":
    unittest.main()
