"""The leftover and purge lists name only paths the current product can still create.

Dropped as stale (no creator in cli/: the one-service installer writes /usr/local/bin/pb on Linux and
/Library/Application Support/Paperboat/bin/pb, linked from /usr/local/bin/pb, on macOS; statedir.Base() and
statedir.RunDir() are /var/lib/paperboat and /run/paperboat on Linux, the service binary is /usr/lib/paperboat/pb (8f2f303ea0), /Library/Application Support/Paperboat
and /var/run/paperboat on macOS; the machine guard's state and socket are /var/lib/paperboat-machineguard and
/run/paperboat-machineguard on Linux): the old multi-service layout paths (/usr/local/libexec/paperboat,
/Library/PrivilegedHelperTools/Paperboat, /run/paperboat-hostd, /run/paperboat-updated,
/var/lib/paperboat-updated), /var/lib/paperboat-installer, /usr/local/lib/paperboat,
/opt/paperboat, /usr/bin/pb, /opt/homebrew/bin/pb and ~/.local/bin/pb, which no install writes.
"""
import re
import unittest

from e2e.core import config
from e2e.fixtures import hostmark, one_pb
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice
from e2e.platforms.windows import WindowsDevice

STALE = ('/var/lib/paperboat-installer', '/var/lib/paperboat-updated', '/usr/local/lib/paperboat', '/usr/local/libexec/paperboat', '/opt/paperboat',
         'PrivilegedHelperTools', '/run/paperboat-hostd', '/run/paperboat-updated',
         '/usr/bin/pb', '/opt/homebrew/bin/pb', '.local/bin/pb', '/Library/Paperboat')

LISTS = {'linux LEFTOVERS': LinuxDevice.LEFTOVERS, 'linux PURGE': LinuxDevice.PURGE,
         'macos LEFTOVERS': MacDevice.LEFTOVERS, 'macos PURGE': MacDevice.PURGE,
         'container INSIDE': ContainerDevice.INSIDE,
         'windows LEFTOVERS': WindowsDevice.LEFTOVERS, 'windows PURGE': WindowsDevice.PURGE,
         'one_pb linux': one_pb.SYSTEM['linux'], 'one_pb macos': one_pb.SYSTEM['macos'],
         'hostmark MAC_READ': hostmark.MAC_READ}


def smoke_text(name):
    return (config.DEVICE_SMOKE / name).read_text(encoding='utf-8')


def token(text, path):
    return re.search(r'(?<![\w./-])' + re.escape(path) + r'(?![\w/-])', text) is not None


class LeftoverPathsTest(unittest.TestCase):

    def test_no_stale_path_in_any_list(self):
        texts = dict(LISTS)
        for name in ('uninstall_inventory.py', 'xplat_commands.py', 'recipe_devices.py'):
            texts[f'device-smoke {name}'] = smoke_text(name)
        for where, text in texts.items():
            for stale in STALE:
                self.assertNotIn(stale, text, f'{stale} is back in {where}')

    def test_linux_run_dirs_are_checked_and_purged(self):
        for where in (LinuxDevice.LEFTOVERS, LinuxDevice.PURGE):
            self.assertTrue(token(where, '/run/paperboat'))
            self.assertTrue(token(where, '/run/paperboat-machineguard'))
            self.assertTrue(token(where, '/var/lib/paperboat'))
            self.assertTrue(token(where, '/var/lib/paperboat-machineguard'))
            self.assertTrue(token(where, '/usr/lib/paperboat'), 'the service binary (8f2f303ea0)')

    def test_macos_binary_and_run_dir_are_checked(self):
        self.assertIn('/Library/Application Support/Paperboat/bin/pb', MacDevice.LEFTOVERS)
        self.assertIn('/Library/Application Support/Paperboat/bin/pb', one_pb.SYSTEM['macos'])
        self.assertTrue(token(MacDevice.LEFTOVERS, '/var/run/paperboat'))
        self.assertTrue(token(MacDevice.PURGE, '/var/run/paperboat'))

    def test_container_run_dirs_are_checked(self):
        # A root container's foreground daemon is not user mode, so its RunDir is /run/paperboat too;
        # a --user container's sockets stay under its state dir (/var/lib/paperboat/run) and
        # $XDG_RUNTIME_DIR/paperboat, both already in INSIDE.
        self.assertTrue(token(ContainerDevice.INSIDE, '/run/paperboat'))
        self.assertTrue(token(ContainerDevice.INSIDE, '/run/paperboat-machineguard'))
        self.assertTrue(token(ContainerDevice.INSIDE, '/var/lib/paperboat'))
