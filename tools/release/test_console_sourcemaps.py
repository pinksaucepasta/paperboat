#!/usr/bin/env python3
"""tools/release/console-sourcemaps.sh with a stand-in sentry-cli.

PB_CONSOLE_BUILD=<console dir> PB_CONSOLE_DIST=<dist name> also checks a real production build made with
PB_CONSOLE_SOURCE_MAPS=1 (on a copy; the build is not changed).
"""
import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent / "console-sourcemaps.sh"
RELEASE = "0123456789abcdef0123456789abcdef01234567"
DSN = "https://publickey@errors.example.test/2"
TOKEN = "test-token-value"


class Case(unittest.TestCase):
    """A fake build, a stand-in sentry-cli and a token file."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp)
        self.build = self.tmp / "build"
        for name in ("d/static/chunks/a.js", "d/static/chunks/a.js.map", "d/static/chunks/a.css.map",
                     "d/server/page.js", "d/server/page.js.map", "public/worker.js.map", "public/icon.svg"):
            (self.build / name).parent.mkdir(parents=True, exist_ok=True)
            (self.build / name).write_text("x")
        self.log = self.tmp / "calls"
        self.cli = self.tmp / "sentry-cli"
        # Records each call, its destination and the maps present at that moment; UPLOAD_EXIT fails the upload.
        self.cli.write_text(
            "#!/bin/sh\n"
            f'echo "$* url=${{SENTRY_URL:-}} org=${{SENTRY_ORG:-}} project=${{SENTRY_PROJECT:-}} token=${{SENTRY_AUTH_TOKEN:-}}'
            f' maps=$(find "$PB_STATIC" -name "*.js.map" | wc -l)" >>"{self.log}"\n'
            '[ "$2" != upload ] || exit "${UPLOAD_EXIT:-0}"\n'
            # inject rewrites every script in the directory it is given; INJECT_EXIT stops it halfway.
            'find "$3" -name "*.js" -exec sh -c \'printf "${INJECT_EXIT:+trunc}" >"$1"; [ -n "${INJECT_EXIT:-}" ] || '
            'printf injected >"$1"\' _ {} \\;\n'
            'exit "${INJECT_EXIT:-0}"\n')
        self.cli.chmod(0o755)
        self.token = self.tmp / "token"
        self.token.write_text(TOKEN + "\n")
        self.token.chmod(0o600)

    def run_script(self, build=None, dist="d", **env):
        build = build or self.build
        clean = {k: v for k, v in os.environ.items() if not k.startswith(("SENTRY_", "PAPERBOAT_SENTRY_", "PB_GLITCHTIP_", "PB_SOURCEMAP_"))}
        clean.update({"SENTRY_CLI": str(self.cli), "PB_GLITCHTIP_TOKEN_FILE": str(self.token),
                      "PAPERBOAT_SENTRY_DSN": DSN, "PB_STATIC": str(build / dist / "static"), **env})
        return subprocess.run(["sh", str(SCRIPT), str(build), dist, RELEASE], env=clean, capture_output=True, text=True)

    def calls(self):
        return self.log.read_text().splitlines() if self.log.exists() else []

    def served_maps(self, build=None, dist="d"):
        build = build or self.build
        return [p for root in (build / dist / "static", build / dist / "server", build / "public") for p in root.rglob("*.map")]


class SourceMaps(Case):
    def assert_warned(self, done, text):
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn("WARNING", done.stderr)
        self.assertIn(text, done.stderr)
        self.assertNotIn(TOKEN, done.stdout + done.stderr)
        self.assertEqual(self.served_maps(), [])

    def test_uploads_the_release_then_removes_served_maps(self):
        done = self.run_script()
        self.assertEqual(done.returncode, 0, done.stderr)
        inject, inject_server, upload, upload_server = self.calls()
        static, server = self.build / "d/static", self.build / "d/server"
        self.assertTrue(inject.startswith(f"sourcemaps inject {self.build}/static.inject "), inject)
        self.assertTrue(inject_server.startswith(f"sourcemaps inject {self.build}/server.inject "), inject_server)
        self.assertNotIn(TOKEN, inject + inject_server)
        # Every upload goes to the GlitchTip named by the console's DSN, under the release; the browser maps carry the url prefix.
        self.assertEqual(upload, f"sourcemaps upload --release {RELEASE} --url-prefix ~/_next/static {static} "
                                 f"url=https://errors.example.test org=paperboat project=console token={TOKEN} maps=1")
        self.assertEqual(upload_server, f"sourcemaps upload --release {RELEASE} {server} "
                                        f"url=https://errors.example.test org=paperboat project=console token={TOKEN} maps=1")
        self.assertEqual(self.served_maps(), [])
        self.assertEqual((self.build / "d/static/chunks/a.js").read_text(), "injected")
        self.assertEqual((self.build / "d/server/page.js").read_text(), "injected")
        self.assertFalse((self.build / "static.inject").exists() or (self.build / "server.inject").exists())
        self.assertTrue((self.build / "public/icon.svg").exists())
        self.assertNotIn(TOKEN, done.stdout + done.stderr)

    def test_the_admin_panel_uploads_to_its_own_project(self):
        done = self.run_script(PB_SOURCEMAP_PROJECT="admin")
        self.assertEqual(done.returncode, 0, done.stderr)
        uploads = [c for c in self.calls() if "sourcemaps upload" in c]
        self.assertEqual(len(uploads), 2)
        for upload in uploads:
            self.assertIn("url=https://errors.example.test org=paperboat project=admin ", upload)

    def test_a_failed_upload_warns_and_still_removes_maps(self):
        self.assert_warned(self.run_script(UPLOAD_EXIT="1"), "upload failed")

    def test_a_failed_inject_leaves_the_scripts_as_built(self):
        self.assert_warned(self.run_script(INJECT_EXIT="1"), "could not inject")
        self.assertEqual((self.build / "d/static/chunks/a.js").read_text(), "x")
        self.assertEqual((self.build / "d/server/page.js").read_text(), "x")
        self.assertFalse((self.build / "static.inject").exists() or (self.build / "server.inject").exists())
        self.assertEqual(len(self.calls()), 1)

    def test_a_token_file_open_to_others_is_not_used(self):
        self.token.chmod(0o644)
        self.assert_warned(self.run_script(), "open to other users")
        self.assertEqual(self.calls(), [])

    def test_without_a_token_nothing_is_uploaded(self):
        self.assert_warned(self.run_script(PB_GLITCHTIP_TOKEN_FILE=str(self.tmp / "none")), "no upload token")
        self.assertEqual(self.calls(), [])

    def test_without_a_dsn_nothing_is_uploaded(self):
        self.assert_warned(self.run_script(PAPERBOAT_SENTRY_DSN=""), "no GlitchTip address")
        self.assertEqual(self.calls(), [])

    def test_a_build_without_maps_warns(self):
        (self.build / "d/static/chunks/a.js.map").unlink()
        (self.build / "d/server/page.js.map").unlink()
        self.assert_warned(self.run_script(), "no source maps")
        self.assertEqual(self.calls(), [])

    def test_a_failed_server_upload_warns_and_still_removes_maps(self):
        self.cli.write_text(self.cli.read_text().replace('[ "$2" != upload ] || exit "${UPLOAD_EXIT:-0}"',
                                                         '[ "$2" != upload ] || [ "$5" = --url-prefix ] || exit 1'))
        self.assert_warned(self.run_script(), "server source map upload failed")

    def test_an_image_build_keeps_the_maps_beside_it_and_uploads_them_later(self):
        kept = self.tmp / "kept"
        done = self.run_script(PB_SOURCEMAP_KEEP=str(kept), PB_GLITCHTIP_TOKEN_FILE=str(self.tmp / "none"))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse(any("upload" in c for c in self.calls()))
        self.assertEqual(self.served_maps(), [])
        for name in ("static/chunks/a.js", "server/page.js"):
            self.assertEqual((kept / name).read_text(), (self.build / "d" / name).read_text())
            self.assertTrue((kept / (name + ".map")).exists())
        self.log.unlink()
        done = self.run_script(kept, ".")
        self.assertIn("uploaded the source maps", done.stdout, done.stderr)
        self.assertEqual(len([c for c in self.calls() if "sourcemaps upload" in c]), 2)

    def test_an_image_build_fails_without_debug_ids(self):
        self.assertNotEqual(self.run_script(PB_SOURCEMAP_KEEP=str(self.tmp / "kept"), INJECT_EXIT="1").returncode, 0)

    def test_a_missing_build_fails(self):
        self.assertNotEqual(self.run_script(dist="other").returncode, 0)


@unittest.skipUnless(os.environ.get("PB_CONSOLE_BUILD"), "needs a production build: set PB_CONSOLE_BUILD")
class ProductionBuild(Case):
    def test_no_map_is_left_in_the_served_output(self):
        source, dist = Path(os.environ["PB_CONSOLE_BUILD"]), os.environ.get("PB_CONSOLE_DIST", ".next")
        build = self.tmp / "real"
        shutil.copytree(source / dist / "static", build / dist / "static")
        shutil.copytree(source / "public", build / "public")
        before = len(self.served_maps(build, dist))
        self.assertGreater(before, 0, "the production build made no browser source maps")
        done = self.run_script(build, dist)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn(f"sourcemaps upload --release {RELEASE} ", self.calls()[-1])
        self.assertEqual(self.served_maps(build, dist), [])
        print(f"\n{before} source maps in the build, 0 after; upload invoked for {RELEASE}")


if __name__ == "__main__":
    unittest.main()
