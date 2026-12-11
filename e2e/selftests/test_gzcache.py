"""A build binary is gzipped once and reused (build.ensure_gz): staging it to many hosts never re-gzips on
the controller, a changed binary is never served its stale .gz, and concurrent callers compress once."""
import gzip
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

from e2e.fixtures import build

REAL_RUN = subprocess.run


class EnsureGz(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.binary = Path(directory.name) / 'pb'
        self.binary.write_bytes(b'binary ' * 1000)
        self.compressions = 0
        self._count_lock = threading.Lock()

    def counting_run(self, arguments, **kwargs):
        if arguments[:1] == ['gzip']:
            with self._count_lock:
                self.compressions += 1
        return REAL_RUN(arguments, **kwargs)

    def ensure(self, sha=None):
        with mock.patch.object(build.subprocess, 'run', self.counting_run):
            return build.ensure_gz(self.binary, sha)

    def test_compressed_once_and_reused_with_a_sidecar_naming_the_binary(self):
        compressed = self.ensure()
        self.assertEqual(self.ensure(), compressed)
        self.assertEqual(self.compressions, 1)
        self.assertEqual(gzip.decompress(compressed.read_bytes()), self.binary.read_bytes())
        self.assertEqual(Path(f'{compressed}.sha256').read_text().strip(), build.digest(self.binary))

    def test_a_changed_binary_is_not_served_its_stale_gz(self):
        compressed = self.ensure()
        self.binary.write_bytes(b'changed ' * 500)
        self.assertEqual(self.ensure(), compressed)
        self.assertEqual(self.compressions, 2)
        self.assertEqual(gzip.decompress(compressed.read_bytes()), self.binary.read_bytes())

    def test_a_wrong_sidecar_is_rebuilt(self):
        compressed = self.ensure()
        Path(f'{compressed}.sha256').write_text('0' * 64 + '\n')
        self.ensure()
        self.assertEqual(self.compressions, 2)
        self.assertEqual(Path(f'{compressed}.sha256').read_text().strip(), build.digest(self.binary))

    def test_concurrent_callers_compress_once(self):
        results = []

        def call():
            results.append(self.ensure())

        threads = [threading.Thread(target=call) for _ in range(8)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertEqual(self.compressions, 1)
        self.assertEqual(len(results), 8)
        self.assertEqual(gzip.decompress(results[0].read_bytes()), self.binary.read_bytes())


if __name__ == '__main__':
    unittest.main()
