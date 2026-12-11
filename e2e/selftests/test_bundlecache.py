"""A packed bundle is made once per distinct content on this controller (fixtures/bundlecache.py): cells
(stage_fixtures and the smoke closure packs) reuse it instead of re-packing and re-gzipping per cell, a
changed input is re-packed, and concurrent callers pack once."""
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock

from e2e.fixtures import bundlecache


class Cached(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.source = Path(directory.name) / 'a.py'
        self.source.write_text('one\n')
        self.made = 0
        self._count_lock = threading.Lock()
        patcher = mock.patch.object(bundlecache, 'CACHE', Path(directory.name) / 'cache')
        patcher.start()
        self.addCleanup(patcher.stop)
        bundlecache._memory.clear()
        self.addCleanup(bundlecache._memory.clear)

    def make(self):
        with self._count_lock:
            self.made += 1
        return self.source.read_bytes()

    def cached(self):
        return bundlecache.cached('test', [('a.py', self.source)], self.make)

    def test_packed_once_and_reused(self):
        self.assertEqual(self.cached(), b'one\n')
        self.assertEqual(self.cached(), b'one\n')
        self.assertEqual(self.made, 1)

    def test_a_changed_input_is_repacked(self):
        self.assertEqual(self.cached(), b'one\n')
        self.source.write_text('two\n')
        self.assertEqual(self.cached(), b'two\n')
        self.assertEqual(self.made, 2)

    def test_concurrent_callers_pack_once(self):
        results = []
        threads = [threading.Thread(target=lambda: results.append(self.cached())) for _ in range(8)]
        for thread in threads:
            thread.start()
        for thread in threads:
            thread.join()
        self.assertEqual(self.made, 1)
        self.assertEqual(results, [b'one\n'] * 8)


if __name__ == '__main__':
    unittest.main()
