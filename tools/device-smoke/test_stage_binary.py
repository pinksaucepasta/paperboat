"""stage_binary streams a build gzipped once per host and copies host-local after that (scp's SFTP crawled on the VM link).
The .gz beside the build is compressed once (stage_gzip, under a flock, freshness by its .sha256 sidecar
naming the build's sha256) and reused by every staging; a stale .gz is rebuilt, never streamed."""
import gzip
import hashlib
import os
import shutil
import stat
import subprocess
import tempfile
import unittest
from pathlib import Path

HERE = Path(__file__).resolve().parent


class StageBinary(unittest.TestCase):
    def test_first_staging_streams_and_caches_then_a_second_copies_host_local(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            log = tmp / 'ssh.log'
            shim = tmp / 'bin'
            shim.mkdir()
            # ssh HOST CMD: HOST is ignored, CMD runs here with this process's stdin (a pipe stands in for the VM)
            (shim / 'ssh').write_text('#!/bin/bash\nwhile [ "${1:0:1}" = - ]; do shift; done\nshift\necho "$1" >> %s\nexec bash -c "$1"\n' % log)
            (shim / 'ssh').chmod(0o755)
            build = tmp / 'pb'
            build.write_bytes(os.urandom(1) * 100_000 + os.urandom(2000))  # compressible, unique per run
            env = dict(os.environ, PATH='%s:%s' % (shim, os.environ['PATH']))
            first, second = tmp / 'first', tmp / 'second'
            script = 'set -e; . %s/stage_binary.sh; stage_binary %s fakehost %s; stage_binary %s fakehost %s' % (HERE, build, first, build, second)
            try:
                subprocess.run(['bash', '-c', script], check=True, env=env, timeout=60)
                self.assertEqual(first.read_bytes(), build.read_bytes())
                self.assertEqual(second.read_bytes(), build.read_bytes())
                self.assertTrue(stat.S_IMODE(first.stat().st_mode) & 0o111, 'a staged build must be executable')
                calls = log.read_text().splitlines()
                streams = [c for c in calls if 'gunzip' in c]
                self.assertEqual(len(streams), 1, 'the build crossed the link %d times: %s' % (len(streams), calls))
            finally:
                subprocess.run('rm -f /tmp/.pb-stage-$(sha256sum %s | cut -c1-24)*' % build, shell=True)  # the shim kept the cache on this machine's /tmp

    def gzip_shim(self, tmp):
        """A gzip that counts its calls in <tmp>/gzip.count and otherwise is the real gzip."""
        count = tmp / 'gzip.count'
        shim = tmp / 'bin'
        shim.mkdir(exist_ok=True)
        (shim / 'gzip').write_text('#!/bin/bash\necho x >> %s\nexec %s "$@"\n' % (count, shutil.which('gzip')))
        (shim / 'gzip').chmod(0o755)
        return count, dict(os.environ, PATH='%s:%s' % (shim, os.environ['PATH']))

    def stage_gzip(self, build, env, out):
        sha = hashlib.sha256(build.read_bytes()).hexdigest()
        script = '. %s/stage_binary.sh; stage_gzip %s %s' % (HERE, build, sha)
        with open(out, 'wb') as sink:
            subprocess.run(['bash', '-c', script], check=True, env=env, timeout=60, stdout=sink)

    def test_stage_gzip_compresses_once_and_reuses_the_gz(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            count, env = self.gzip_shim(tmp)
            build = tmp / 'pb'
            build.write_bytes(b'data ' * 5000)
            first, second = tmp / 'first.gz', tmp / 'second.gz'
            self.stage_gzip(build, env, first)
            self.stage_gzip(build, env, second)
            self.assertEqual(len(count.read_text().splitlines()), 1, 'the build was gzipped more than once')
            self.assertEqual(gzip.decompress(first.read_bytes()), build.read_bytes())
            self.assertEqual(second.read_bytes(), first.read_bytes())

    def test_stage_gzip_never_streams_a_stale_gz(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            count, env = self.gzip_shim(tmp)
            build = tmp / 'pb'
            build.write_bytes(b'first ' * 5000)
            self.stage_gzip(build, env, tmp / 'first.gz')
            build.write_bytes(b'second ' * 5000)
            out = tmp / 'second.gz'
            self.stage_gzip(build, env, out)
            self.assertEqual(len(count.read_text().splitlines()), 2)
            self.assertEqual(gzip.decompress(out.read_bytes()), build.read_bytes())

    @unittest.skipUnless(shutil.which('flock'), 'flock')
    def test_concurrent_stage_gzip_compresses_once(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            count, env = self.gzip_shim(tmp)
            build = tmp / 'pb'
            build.write_bytes(os.urandom(200_000))
            sha = hashlib.sha256(build.read_bytes()).hexdigest()
            script = '. %s/stage_binary.sh; stage_gzip %s %s' % (HERE, build, sha)
            sinks = [open(tmp / ('out%d.gz' % i), 'wb') for i in range(4)]
            try:
                processes = [subprocess.Popen(['bash', '-c', script], env=env, stdout=sink) for sink in sinks]
                for process in processes:
                    self.assertEqual(process.wait(timeout=60), 0)
            finally:
                for sink in sinks:
                    sink.close()
            self.assertEqual(len(count.read_text().splitlines()), 1, 'concurrent stagings gzipped more than once')
            for i in range(4):
                self.assertEqual(gzip.decompress((tmp / ('out%d.gz' % i)).read_bytes()), build.read_bytes())

    def test_local_host_is_a_plain_copy(self):
        with tempfile.TemporaryDirectory() as tmp:
            build, dest = Path(tmp) / 'pb', Path(tmp) / 'out'
            build.write_bytes(b'x' * 1000)
            subprocess.run(['bash', '-c', '. %s/stage_binary.sh; stage_binary %s local %s' % (HERE, build, dest)], check=True, timeout=30)
            self.assertEqual(dest.read_bytes(), build.read_bytes())
            self.assertTrue(stat.S_IMODE(dest.stat().st_mode) & 0o111)


if __name__ == '__main__':
    unittest.main()
