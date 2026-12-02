"""linuxpool.sh: the 1-80 slot range, its ssh host patterns and `plan` (which owner account takes which slot)."""
import fnmatch
import os
import pathlib
import re
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
SS = '\n'.join(f'LISTEN 0 128 127.0.0.1:{p} 0.0.0.0:*' for p in (22400, 22401, 22460, 22461, 22480, 22481)) + '\n'


class LinuxpoolPlanTest(unittest.TestCase):
    def home(self, owners=None, off=()):
        """owners: {key: ('OWNER/repo', 'FIRST-LAST')} as the runner repositories of the local configuration."""
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        home = pathlib.Path(tmp.name)
        conf = home / '.config' / 'paperboat-dev'
        conf.mkdir(parents=True)
        (home / '.ssh').mkdir()
        (home / '.ssh' / 'winpool_controller').write_text('k')
        bin_dir = home / 'bin'
        bin_dir.mkdir()
        (bin_dir / 'ssh').write_text(f"#!/bin/sh\nprintf '%s' '{SS}'\n")
        (bin_dir / 'ssh').chmod(0o755)
        for key, (repo, slots) in (owners or {}).items():
            (conf / f'{key}.repo').write_text(repo)
            if slots:
                (conf / f'{key}.slots').write_text(slots)
        for key in off:
            (conf / f'{key}.off').write_text('off')
        return home

    def run_pool(self, home, *args):
        env = {**os.environ, 'HOME': str(home), 'WINPOOL_JUMP': 'jump', 'PATH': f'{home}/bin:{os.environ["PATH"]}',
               'LINUXPOOL_OWNER': 'test'}
        return subprocess.run(['bash', str(HERE / 'linuxpool.sh'), *args], env=env, capture_output=True, text=True, timeout=60)

    FOUR = {'linuxpool-gh': ('a/r', None), 'winpool-gh': ('b/r', None), 'linuxpool-org-gh': ('c/r', None),
            'linuxpool-4-gh': ('d/r', None)}

    def test_slot_numbers_1_to_80_are_accepted_and_0_and_81_refused(self):
        home = self.home()
        for n in (1, 20, 21, 60, 61, 80):
            self.assertEqual(self.run_pool(home, 'plan', str(n)).returncode, 0, n)
        for n in ('0', '81', '08', '100', 'x'):
            self.assertEqual(self.run_pool(home, 'plan', n).returncode, 1, n)

    def test_four_owners_run_80_hosts_and_none_goes_over_20(self):
        out = self.run_pool(self.home(self.FOUR), 'plan', '80').stdout
        self.assertIn('can run at once: 80 of 80', out)
        self.assertRegex(out, r'(?m)^1-20 +linuxpool-gh +#1 +22401-22420 +ready, 20 of 20')
        self.assertRegex(out, r'(?m)^21-40 +winpool-gh +#2 +22421-22440 ')
        self.assertRegex(out, r'(?m)^41-60 +linuxpool-org-gh +#3 +22441-22460 ')
        self.assertRegex(out, r'(?m)^61-80 +linuxpool-4-gh +#4 +22461-22480 ')
        counts = [int(c) for c in re.findall(r'owner #\d: (\d+) slots', out)]
        self.assertEqual(counts, [20, 20, 20, 20])

    def test_a_missing_or_switched_off_owner_is_named_and_the_rest_is_short(self):
        owners = {k: v for k, v in self.FOUR.items() if k != 'linuxpool-4-gh'}
        out = self.run_pool(self.home(owners, off=('linuxpool-gh',)), 'plan', '80').stdout
        self.assertIn('switched off (linuxpool-gh.off)', out)
        self.assertIn('not configured (no linuxpool-4-gh.repo)', out)
        self.assertIn('can run at once: 40 of 80', out)
        self.assertIn('short by 40', out)

    def test_two_ranges_of_one_owner_share_its_20_jobs(self):
        owners = {'winpool-gh': ('same/r1', None), 'linuxpool-org-gh': ('same/r2', None)}
        out = self.run_pool(self.home(owners), 'plan', '80').stdout
        self.assertIn('can run at once: 20 of 80', out)
        self.assertEqual(re.findall(r'owner #\d: (\d+) slots', out), ['20'])

    def test_plan_changes_nothing_and_contacts_nobody(self):
        home = self.home(self.FOUR)
        self.run_pool(home, 'plan', '80')
        self.assertEqual(sorted(p.name for p in (home / '.ssh').iterdir()), ['winpool_controller'])

    def test_ssh_hosts_and_tunnel_listing_cover_1_to_80(self):
        home = self.home()
        done = self.run_pool(home, 'list')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual([w for w in done.stdout.split() if w.startswith('linuxpool-')],
                         ['linuxpool-1', 'linuxpool-60', 'linuxpool-61', 'linuxpool-80'])
        hosts, ports = [], {}
        for f in sorted((home / '.ssh').glob('linuxpool*.conf')):
            host = None
            for line in f.read_text().splitlines():
                if line.startswith('Host '):
                    host = line.split()[1:]
                elif line.strip().startswith('Port ') and len(host) == 1:
                    ports[host[0]] = int(line.split()[1])
                elif line.strip().startswith('HostName'):
                    hosts += host
        for n in range(1, 81):
            name = f'linuxpool-{n}'
            self.assertEqual(ports.get(name), 22400 + n, name)
            self.assertTrue(any(fnmatch.fnmatchcase(name, h) for h in hosts), name)


if __name__ == '__main__':
    unittest.main()
