"""An uninstall leftover is a failure only when it can break or change a fresh pb install: services, tasks, drivers,
rules, PATH and registry entries, state and config the next install reads. A directory that holds plain log files and
nothing else is not one (each such log is recorded as `ignored plain log: <path>`); the same directory with a state or
config file, or with a service beside it, still is. The real probes run over a fake shell."""
import unittest
from unittest import mock

from e2e.platforms import base
from e2e.platforms.container import ContainerDevice
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.macos import MacDevice
from e2e.platforms.windows import WindowsDevice

WIN_DIR = 'C:\\ProgramData\\Paperboat'
WIN_LOG = WIN_DIR + '\\Paperboat-u6eb615392139b750057e2e0b-b8e950d46580abf5ecc0ae9dd055f268-startup-error.log'


def answer(stdout, code=0):
    return mock.Mock(code=code, stdout=stdout, stderr='', output=stdout, ok=lambda: mock.Mock(stdout=stdout))


def device(cls, probe, files):
    """`cls` over a shell that answers the leftovers probe with `probe` and the file listing with `files` (a string,
    or an exit code for a listing that fails)."""
    d = cls.__new__(cls)
    d.label = 'machine'
    d.logs_saved = False
    d.ignored = []
    d.ignored_log = d.ignored.append

    def sh(script, **_):
        listing = 'Get-Item -Force -LiteralPath' in script or ' -type l -exec echo link:' in script
        if listing:
            return answer('', files) if isinstance(files, int) else answer(files)
        return answer(probe)
    d.sh = sh
    if cls is ContainerDevice:
        d.INSIDE = ContainerDevice.INSIDE
    return d


class Windows(unittest.TestCase):
    def left(self, probe, files):
        d = device(WindowsDevice, probe, files)
        return d.leftovers(), d.ignored

    def test_a_state_directory_with_only_the_generation_log_is_not_a_leftover_and_is_recorded(self):
        left, ignored = self.left(f'state {WIN_DIR}\n', WIN_LOG + '\n')
        self.assertEqual(left, [])
        self.assertEqual(ignored, [WIN_LOG])  # the line `ignored plain log: <path>` is written from it (fixtures/devices.py)

    def test_the_same_directory_with_a_state_or_config_file_still_fails(self):
        for other in ('\\users.db', '\\config.json', '\\state\\instance', '\\paperboatd.toml'):
            left, ignored = self.left(f'state {WIN_DIR}\n', WIN_LOG + f'\n{WIN_DIR}{other}\n')
            self.assertEqual(left, [f'state {WIN_DIR}'], other)
            self.assertEqual(ignored, [], other)

    def test_a_service_process_or_other_directory_beside_a_log_still_fails(self):
        probe = f'state {WIN_DIR}\nunit Paperboat Running\nprocess 12 pb\n'
        left, ignored = self.left(probe, WIN_LOG + '\n')
        self.assertEqual(left, ['unit Paperboat Running', 'process 12 pb'])  # the log directory alone is excused
        self.assertEqual(ignored, [WIN_LOG])

    def test_what_cannot_be_shown_is_not_excused(self):
        for files in ('', 1, 'link:' + WIN_DIR + '\\x.log\n'):
            left, ignored = self.left(f'state {WIN_DIR}\n', files)
            self.assertEqual(left, [f'state {WIN_DIR}'], files)
            self.assertEqual(ignored, [])

    def test_a_clean_host_has_no_state_line_to_excuse(self):
        self.assertEqual(self.left('', '')[0], [])


class Posix(unittest.TestCase):
    def check(self, cls, state):
        log = f'{state}/paperboatd.log'
        d = device(cls, f'state {state}\n', log + '\n')
        self.assertEqual((d.leftovers(), d.ignored), ([], [log]))
        d = device(cls, f'state {state}\nunit /etc/systemd/system/paperboatd.service\n', log + '\n')
        self.assertEqual(d.leftovers(), ['unit /etc/systemd/system/paperboatd.service'])
        for other in ('state.json', 'identity', 'config.toml', 'paperboatd.log.d/key'):
            d = device(cls, f'state {state}\n', f'{log}\n{state}/{other}\n')
            self.assertEqual(d.leftovers(), [f'state {state}'], other)
            self.assertEqual(d.ignored, [], other)
        d = device(cls, f'binary /usr/local/bin/pb\nstate {state}\n', log + '\n')
        self.assertEqual(d.leftovers(), ['binary /usr/local/bin/pb'])

    def test_linux(self):
        self.check(LinuxDevice, '/home/runner/.local/state/paperboat')

    def test_macos(self):
        self.check(MacDevice, '/Users/runner/Library/Application Support/Paperboat')

    def test_a_directory_with_no_file_listing_or_a_failing_listing_stays(self):
        for files in ('', 2):
            d = device(LinuxDevice, 'state /var/lib/paperboat\n', files)
            self.assertEqual(d.leftovers(), ['state /var/lib/paperboat'])

    def test_a_container_with_only_logs_inside(self):
        d = device(ContainerDevice, 'state /var/lib/paperboat 3 entries\nprocess 7 pb\n', '/var/lib/paperboat/paperboatd.log\n')
        self.assertEqual(d.installed_leftovers(), ['process 7 pb'])
        self.assertEqual(d.ignored, ['/var/lib/paperboat/paperboatd.log'])
        d = device(ContainerDevice, 'state /etc/paperboat 2 entries\n', '/etc/paperboat/paperboatd.log\n/etc/paperboat/identity\n')
        self.assertEqual(d.installed_leftovers(), ['state /etc/paperboat 2 entries'])


class Names(unittest.TestCase):
    def test_only_plain_logs_and_dumps_count(self):
        for name in ('/x/a.log', '/x/a.LOG', '/x/a.log.1', '/x/a.log.gz', 'C:\\p\\a-startup-error.log', '/x/crash.dmp'):
            self.assertTrue(base.is_plain_log(name), name)
        for name in ('/x/a.logic', '/x/log', '/x/config.json', '/x/state.db', '/x/identity', '/x/a.log.d/key', 'link:/x/a.log',
                     '/x/a.log.conf', 'C:\\p\\paperboatd.toml'):
            self.assertFalse(base.is_plain_log(name), name)


if __name__ == '__main__':
    unittest.main()
