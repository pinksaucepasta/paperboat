"""pool_floor.sh: the free-host floor is topped up with on-demand runners, and only that far (mocks only)."""
import os
import pathlib
import shutil
import subprocess
import tempfile
import unittest

HERE = pathlib.Path(__file__).resolve().parent
# `<pool>.sh ondemand`: hands out the next number, with the on-demand mark the real one writes; STUB_FAIL refuses.
POOL = '''#!/bin/bash
echo "$(basename "$0" .sh) $*" >> "$STUB_LOG"
[ -z "${STUB_FAIL:-}" ] || { echo "no free slot" >&2; exit 1; }
pool=$(basename "$0" .sh); dir=$HOME/.ssh/$pool-claims; mkdir -p "$dir"
exec 3>>"$dir/stub.lock"; flock 3
n=$(( $(cat "$dir/stub.next" 2>/dev/null || echo 0) + 1 )); echo $n > "$dir/stub.next"
echo owner > "$dir/$n"; echo 9999999999 > "$dir/$n.ondemand"
echo "waiting" >&2; echo "$pool-$n"
'''


class FloorTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = pathlib.Path(tmp.name)
        self.home = self.root / 'home'
        self.home.mkdir()
        shutil.copy(HERE / 'pool_floor.sh', self.root / 'pool_floor.sh')
        for name in ('linuxpool.sh', 'winpool.sh'):
            (self.root / name).write_text(POOL)
        self.board = self.root / 'board.txt'
        (self.root / 'runner').write_text('#!/bin/bash\ncat "$STUB_BOARD"\n')
        (self.root / 'ssh').write_text('#!/bin/bash\necho "ssh ${@: -2:1}" >> "$STUB_LOG"\n')
        for name in ('runner', 'ssh'):
            (self.root / name).chmod(0o755)
        self.calls, self.log = self.root / 'calls', self.root / 'floor.log'

    def round(self, board, **extra):
        self.board.write_text(board)
        self.calls.write_text('')
        env = dict(os.environ, HOME=str(self.home), PATH=f'{self.root}:{os.environ["PATH"]}', STUB_BOARD=str(self.board),
                   STUB_LOG=str(self.calls), PB_RUNNER=str(self.root / 'runner'), POOL_FLOOR_LOG=str(self.log),
                   POOL_FLOOR_STATE=str(self.root / 'state'), FLOOR_LINUX='3', FLOOR_WINDOWS='0', **extra)
        done = subprocess.run(['bash', str(self.root / 'pool_floor.sh'), 'once'], env=env, capture_output=True,
                              text=True, timeout=60)
        self.assertEqual(done.returncode, 0, done.stderr)
        return self.calls.read_text().splitlines()

    def test_only_the_shortfall_is_started_and_becomes_a_free_floor_runner(self):
        board = ('az-eas-1 up FREE | no lease end\naz-eas-2 up held 5m lane: x | no lease end\n'
                 'linuxpool-33 up FREE | lease ends 10:00 IST (29m left)\n')  # too little lease left to count
        calls = self.round(board)
        self.assertEqual(calls, ['linuxpool ondemand 3'] * 2)
        claims = self.home / '.ssh' / 'linuxpool-claims'
        for n in ('1', '2'):
            self.assertGreater(int((claims / f'{n}.floor').read_text()), 0)
            self.assertEqual((claims / f'{n}.ondemand').read_text(), '')  # `runner take` may hand it out
            self.assertEqual((claims / n).read_text(), '')

    def test_a_met_floor_starts_nothing_and_only_needed_floor_runners_are_kept_alive(self):
        claims = self.home / '.ssh' / 'linuxpool-claims'
        claims.mkdir(parents=True)
        for n in (1, 2, 3):
            (claims / f'{n}.floor').write_text('9999999999\n')
        board = ('az-eas-1 up FREE | no lease end\nlinuxpool-40 up FREE | lease ends 10:00 IST (90m left)\n' +
                 ''.join(f'linuxpool-{n} up FREE | lease ends 10:00 IST ({100 + n}m left)\n' for n in (1, 2, 3)))
        calls = self.round(board)
        subprocess.run(['sleep', '1'], check=True)  # the logins run in the background
        calls = self.calls.read_text().splitlines()
        self.assertEqual(calls, ['ssh linuxpool-3'])  # 3 wanted, 2 covered without paid ones: one login, longest lease

    def test_a_held_floor_runner_is_kept_alive(self):
        claims = self.home / '.ssh' / 'linuxpool-claims'
        claims.mkdir(parents=True)
        (claims / '4.floor').write_text('9999999999\n')
        board = ('az-a-1 up FREE\naz-a-2 up FREE\naz-a-3 up FREE\n'
                 'linuxpool-4 up held 50m lane: idle yet | lease ends 10:00 IST (100m left)\n'
                 'linuxpool-5 up held 50m lane: github | lease ends 10:00 IST (100m left)\n')
        self.round(board)
        subprocess.run(['sleep', '1'], check=True)  # the logins run in the background
        self.assertEqual(self.calls.read_text().splitlines(), ['ssh linuxpool-4'])

    def test_a_refused_start_waits_before_the_next_one(self):
        self.assertEqual(len(self.round('', STUB_FAIL='1')), 3)
        self.assertEqual(self.round('', STUB_FAIL='1'), [])
        self.assertIn('Blacksmith start FAILED', self.log.read_text())

    def test_a_held_host_about_to_end_is_warned_about_once(self):
        board = ('az-a-1 up FREE\naz-a-2 up FREE\naz-a-3 up FREE\n'
                 'linuxpool-7 up held 50m lane: long | lease ends 07:00 IST (25m left) ENDING: move to another host\n')
        self.round(board)
        self.round(board.replace('held 50m', 'held 49m').replace('25m left', '24m left'))
        self.assertEqual(self.log.read_text().count('WARNING held host ends'), 1)


if __name__ == '__main__':
    unittest.main()
