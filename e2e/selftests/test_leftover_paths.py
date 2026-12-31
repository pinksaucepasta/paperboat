"""The leftover and purge lists name the paths the current product creates."""
import re
import unittest

from e2e.fixtures import hostmark, one_pb
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice


def token(text, path):
    return re.search(r'(?<![\w./-])' + re.escape(path) + r'(?![\w/-])', text) is not None


class LeftoverPathsTest(unittest.TestCase):

    def test_linux_run_dirs_are_checked_and_purged(self):
        for where in (LinuxDevice.LEFTOVERS, LinuxDevice.PURGE):
            self.assertTrue(token(where, '/run/paperboat'))
            self.assertTrue(token(where, '/run/paperboat-machineguard'))
            self.assertTrue(token(where, '/var/lib/paperboat'))
            self.assertTrue(token(where, '/var/lib/paperboat-machineguard'))
            self.assertTrue(token(where, '/usr/lib/paperboat'), 'the service binary (8f2f303ea0)')
            self.assertIn('"$HOME/.local/bin/pb"', where)

    def test_macos_binary_and_run_dir_are_checked(self):
        self.assertIn('/Library/Application Support/Paperboat/bin/pb', MacDevice.LEFTOVERS)
        self.assertIn('/Library/Application Support/Paperboat/bin/pb', one_pb.SYSTEM['macos'])
        self.assertIn('"$HOME/.local/bin/pb"', MacDevice.LEFTOVERS)
        self.assertIn('"$HOME/.local/bin/pb"', MacDevice.PURGE)
        self.assertIn('"$HOME/.local/bin/pb"', hostmark.MAC_READ)
        self.assertTrue(token(MacDevice.LEFTOVERS, '/var/run/paperboat'))
        self.assertTrue(token(MacDevice.PURGE, '/var/run/paperboat'))

    def test_container_run_dirs_are_checked(self):
        # A root container's foreground daemon is not user mode, so its RunDir is /run/paperboat too;
        # a --user container's sockets stay under its state dir (/var/lib/paperboat/run) and
        # $XDG_RUNTIME_DIR/paperboat, both already in INSIDE.
        self.assertTrue(token(ContainerDevice.INSIDE, '/run/paperboat'))
        self.assertTrue(token(ContainerDevice.INSIDE, '/run/paperboat-machineguard'))
        self.assertTrue(token(ContainerDevice.INSIDE, '/var/lib/paperboat'))
        self.assertIn('/root/.local/bin/pb', ContainerDevice.INSIDE)
        self.assertIn('/home/*/.local/bin/pb', ContainerDevice.INSIDE)
