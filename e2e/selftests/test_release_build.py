"""The build under test is the published, signed release of the commit under test (build.from_release): refused when it
differs from the commit, when its checksum or signature is wrong; and the runner starts every cell that does not need
G-25's broken candidates at once, while those are still building. The release server is a directory; ssh-keygen is real."""
import gzip
import json
import os
import tempfile
from pathlib import Path
import shutil
import subprocess
import threading
import types
import unittest
from unittest import mock

from e2e.core import platforms as P, runner, verdict as V
from e2e.fixtures import build
from e2e.selftests.test_rollback import COMMIT, temporary

TAG, ORIGIN = '2026.12.02.2', 'https://releases.example.test'
REAL_FETCH = build.fetch


def ssh_keygen(*arguments, cwd):
    return subprocess.run(['ssh-keygen', '-q', *arguments], cwd=cwd, check=True, capture_output=True, timeout=60)


class Release(unittest.TestCase):
    def setUp(self):
        self.root, self.served = temporary(self), temporary(self)
        self.key = self.signer('key')
        self.files = {name: f'{name} of {TAG}'.encode() for name in build.BINARIES}
        self.publish()
        self.fetched = []
        installer = types.SimpleNamespace(stdout=f"x\nallowed_signers='{self.key}'\ny\n")
        for patcher in (mock.patch.object(build, 'CACHE', self.root), mock.patch.object(build, 'fetch', self.fetch),
                        mock.patch.object(build, 'git', return_value=installer),
                        mock.patch.object(build, 'release_differs', return_value=[]),
                        mock.patch.object(build.config, 'release_origin', return_value=ORIGIN)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def signer(self, name):
        """A new key; its allowed_signers line as the installer embeds it."""
        ssh_keygen('-t', 'ed25519', '-N', '', '-f', name, cwd=self.served)
        _type, blob = (self.served / f'{name}.pub').read_text().split()[:2]
        return f'paperboat-release namespaces="paperboat-release" ssh-ed25519 {blob}'

    def publish(self, key='key', first_line=f'# paperboat-release {TAG}'):
        for name, data in self.files.items():
            (self.served / name).write_bytes(data)
        sums = self.served / 'SHA256SUMS'
        sums.write_text(first_line + '\n' + ''.join(f'{build.digest(self.served / name)}  {name}\n' for name in self.files))
        (self.served / 'SHA256SUMS.sig').unlink(missing_ok=True)
        ssh_keygen('-Y', 'sign', '-f', key, '-n', 'paperboat-release', 'SHA256SUMS', cwd=self.served)

    def fetch(self, url, path, limit):
        self.fetched.append(url)
        name = url.rsplit('/', 1)[1]
        self.assertEqual(url, f'{ORIGIN}/{build.RELEASE_REPO}/releases/download/{TAG}/{name}')
        shutil.copy(self.served / name, path)

    def test_a_good_release_is_cached_as_the_build_under_test(self):
        path = build.from_release(TAG, COMMIT)
        self.assertEqual(path, self.root / COMMIT / TAG / 'manifest.json')
        data = build.verify(path, COMMIT)
        self.assertEqual((data['source'], data['tag'], data['version']), ('release', TAG, TAG))
        self.assertEqual(data['artifacts']['pb-linux-amd64']['sha256'], build.digest(self.served / 'pb-linux-amd64'))
        self.assertTrue(os.access(path.parent / 'pb-windows-amd64.exe', os.X_OK))
        for name in build.BINARIES:  # gzipped once beside the binary, its sidecar naming the checked sha256
            compressed = path.parent / f'{name}.gz'
            self.assertEqual(gzip.decompress(compressed.read_bytes()), self.files[name])
            self.assertEqual((path.parent / f'{name}.gz.sha256').read_text().strip(), data['artifacts'][name]['sha256'])
        self.assertEqual(sorted(p.name for p in (self.root / COMMIT).iterdir()), [TAG])  # no partial directory left
        with mock.patch.object(build, 'target_commit', return_value=COMMIT), \
                mock.patch.object(build, 'from_release', side_effect=AssertionError('downloaded again')):
            self.assertEqual(build.ensure(self.root, ['linux']), path)  # reused by every later cell and run

    def test_the_default_is_the_release_and_compile_builds(self):
        with mock.patch.object(build, 'target_commit', return_value=COMMIT), mock.patch.object(build, 'from_release',
                                                                                              return_value='release') as rel, \
                mock.patch.object(build, 'build', return_value='compiled') as compiled:
            for value, wanted in (('', 'release'), ('release', 'release'), ('compile', 'compiled')):
                with mock.patch.dict(os.environ, {'E2E_BUILD_SOURCE': value}):
                    self.assertEqual(build.ensure(self.root, ['linux']), wanted)
            with mock.patch.dict(os.environ, {'E2E_BUILD_SOURCE': 'make'}), self.assertRaisesRegex(V.SetupError, 'compile'):
                build.ensure(self.root, ['linux'])
        self.assertEqual((rel.call_count, compiled.call_count), (2, 1))

    def test_a_release_that_differs_from_the_commit_is_refused_naming_the_files(self):
        with mock.patch.object(build, 'release_differs', return_value=['cli/a.go', 'shared/b.go']), \
                self.assertRaisesRegex(V.SetupError, r'differ \(cli/a.go, shared/b.go\)'):
            build.from_release(TAG, COMMIT)
        self.assertEqual(self.fetched, [])

    def test_a_wrong_checksum_signature_or_release_is_refused_and_nothing_stays_cached(self):
        self.files['pb-linux-arm64'] = b'tampered'
        (self.served / 'pb-linux-arm64').write_bytes(b'tampered')  # signed sums stay those of the original
        with self.assertRaisesRegex(V.SetupError, 'pb-linux-arm64 of release .* signed checksum'):
            build.from_release(TAG, COMMIT)
        self.publish()
        self.signer('other')
        self.publish('other')
        with self.assertRaisesRegex(V.SetupError, 'signature on SHA256SUMS'):
            build.from_release(TAG, COMMIT)
        self.publish(first_line='# paperboat-release 2026.11.01.1')
        with self.assertRaisesRegex(V.SetupError, 'different release'):
            build.from_release(TAG, COMMIT)
        self.publish()
        (self.served / 'SHA256SUMS').write_text((self.served / 'SHA256SUMS').read_text().replace('pb-darwin-arm64', 'x'))
        with self.assertRaisesRegex(V.SetupError, 'signature'):  # edited after signing
            build.from_release(TAG, COMMIT)
        self.assertEqual(list((self.root / COMMIT).iterdir()) if (self.root / COMMIT).exists() else [], [])

    def test_only_a_release_version_and_https_are_taken(self):
        for tag in ('2026.12.11.0', '2026.12.02.2', '2026.12.02.10'):
            self.assertTrue(build.RELEASE_TAG.fullmatch(tag), tag)
        for tag in ('2026.12.02.01', '2026.12.02', '2026.12.2.1'):
            self.assertFalse(build.RELEASE_TAG.fullmatch(tag), tag)
        with self.assertRaisesRegex(V.SetupError, 'not a release version'):
            build.from_release('../x', COMMIT)
        with self.assertRaisesRegex(V.SetupError, 'not https'):
            REAL_FETCH('http://releases.example.test/x', self.root / 'x', 10)


def cell(test_id, needs=()):
    test = types.SimpleNamespace(id=test_id, needs=needs, operator=False, timeout=10)
    return test, P.LINUX, 1


class Background(unittest.TestCase):
    def test_cells_that_do_not_need_the_broken_candidates_start_before_they_exist(self):
        event, started = threading.Event(), []

        def broken_env():
            if not event.wait(10):
                raise V.SetupError('the candidates were waited for before the other cells started')
            return {'E2E_BUILD_BROKEN': '/built/a'}

        def launch(run_dir, run_id, test, platform, copy, broken, lock, announce, extra=None):
            started.append((test.id, extra))
            if len([item for item in started if item[0] != 'G-25']) == 2:
                event.set()  # the candidates are ready once both other cells have started
            return {'id': test.id, 'platform': platform, 'copy': copy, 'verdict': V.PASS}
        cells = [cell('G-25', ('broken-candidate',)), cell('G-04'), cell('G-05')]
        with mock.patch.object(runner, 'launch', launch), mock.patch.object(runner.durations, 'load',
                                                                             side_effect=OSError):
            records = runner.run(temporary(self), 'r', cells, 2, announce=lambda *a, **k: None, broken_env=broken_env)
        self.assertEqual(len(records), 3)
        self.assertEqual([item for item in started if item[0] != 'G-25'], [('G-04', {}), ('G-05', {})])
        self.assertEqual(started[-1], ('G-25', {'E2E_BUILD_BROKEN': '/built/a'}))  # last, and with the candidates

    def test_a_failed_background_build_is_said_and_the_cell_still_starts_to_fail_by_itself(self):
        self.addCleanup(build._broken.clear)
        said = []
        with mock.patch.object(build, 'ensure_broken', side_effect=V.SetupError('no runner')):
            build._broken.clear()
            build.start_broken(Path('/nonexistent/manifest.json'))
            build._broken['thread'].join()
        with mock.patch.object(runner, 'launch', lambda *a, **k: {'id': 'G-25', 'platform': 'linux', 'copy': 1,
                                                                   'verdict': V.SETUP_FAIL} | {'extra': a[-1]}):
            runner.run(temporary(self), 'r', [cell('G-25', ('broken-candidate',))], 1, announce=said.append,
                       broken_env=build.broken_env)
        self.assertTrue(any('building the broken update candidates failed: SetupError: no runner' in line for line in said))

    def test_the_wait_is_bounded(self):
        self.addCleanup(build._broken.clear)
        build._broken.clear()
        build._broken['thread'] = threading.Thread(target=threading.Event().wait, daemon=True)
        build._broken['thread'].start()
        with mock.patch.object(build, 'BROKEN_WAIT_SECONDS', 0.05), self.assertRaisesRegex(V.SetupError, 'not built after'):
            build.broken_paths()


if __name__ == '__main__':
    unittest.main()


class Tracker(unittest.TestCase):
    def test_the_tracker_comes_from_the_binary_and_the_release_from_the_manifest(self):
        from e2e.fixtures import build
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        root = Path(directory.name)
        (root / 'manifest.json').write_text(json.dumps({'version': '2026.12.03.2'}))
        (root / 'pb-linux-amd64').write_bytes(b'\x00junk https://0123456789abcdef0123456789abcdef@o1.ingest.de.sentry.io/42\x00')
        where = build.tracker(root / 'manifest.json')
        self.assertEqual(where, ('o1.ingest.de.sentry.io', '42', 'paperboat:2026.12.03.2'))
        self.assertNotIn('0123456789abcdef', repr(where))  # the key never leaves
        (root / 'pb-linux-amd64').write_bytes(b'no tracker here')
        self.assertIsNone(build.tracker(root / 'manifest.json'))
