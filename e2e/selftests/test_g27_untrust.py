"""G-27 on a Mac that already trusts the Paperboat root: the setup script removes exactly that root, by hash."""
from pathlib import Path
import os
import subprocess
import tempfile
import unittest

from e2e.platforms import macos


class Untrust(unittest.TestCase):
    def test_only_the_paperboat_root_is_deleted_from_the_system_keychain(self):
        directory = Path(tempfile.mkdtemp())
        self.addCleanup(subprocess.run, ['rm', '-rf', str(directory)])
        log = directory / 'calls'
        (directory / 'sudo').write_text('#!/bin/sh\nshift\nexec "$@"\n')  # `sudo -n cmd` -> cmd
        (directory / 'security').write_text(
            '#!/bin/sh\necho "$@" >> "$LOG"\n'
            'case "$1" in find-certificate) printf "SHA-1 hash: AA11\\nSHA-1 hash: BB22\\n";; esac\n')
        for name in ('sudo', 'security'):
            (directory / name).chmod(0o755)
        done = subprocess.run(['sh', '-c', macos.MacDevice.UNTRUST], capture_output=True, text=True,
                              env=dict(os.environ, PATH=f'{directory}:{os.environ["PATH"]}', LOG=str(log)))
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(log.read_text().splitlines(), [
            'find-certificate -a -Z -c Paperboat Local Root CA /Library/Keychains/System.keychain',
            'delete-certificate -Z AA11 /Library/Keychains/System.keychain',
            'delete-certificate -Z BB22 /Library/Keychains/System.keychain'])


if __name__ == '__main__':
    unittest.main()
