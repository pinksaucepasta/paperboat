"""tools/runner-board.sh: a test run needs the caller's own lock on the host (a stand-in board tool)."""
import os
import pathlib
import subprocess
import tempfile
import unittest

TOOLS = pathlib.Path(__file__).resolve().parent
# `guard` answers $STUB_STATE as the real runner does: none (not a board host), mine, taken (it was free), or exit 3.
BOARD = '''#!/bin/bash
echo "$*" >> "$STUB_LOG"
[ "$1" = guard ] || exit 0
[ "$STUB_STATE" != other ] || { echo "held by another lane" >&2; exit 3; }
echo "$STUB_STATE"
'''


class BoardGuardTest(unittest.TestCase):
    def guard(self, state, may_take=''):
        with tempfile.TemporaryDirectory() as tmp:
            board, log = pathlib.Path(tmp) / 'runner', pathlib.Path(tmp) / 'log'
            board.write_text(BOARD)
            board.chmod(0o755)
            log.touch()
            script = f'set -euo pipefail; . {TOOLS}/runner-board.sh; board_may_take={may_take}; ' \
                     'board_guard "lane: run" linuxpool-54; echo ran; board_release'
            done = subprocess.run(['bash', '-c', script], capture_output=True, text=True, timeout=30,
                                  env=dict(os.environ, PB_RUNNER=str(board), STUB_STATE=state, STUB_LOG=str(log)))
            return done, [line.split()[0] for line in log.read_text().splitlines()]

    def test_a_host_nobody_holds_is_refused_and_left_unlocked(self):
        done, calls = self.guard('taken')
        self.assertEqual((done.returncode, done.stdout), (3, ''), done.stderr)
        self.assertIn('you do not hold it', done.stderr)
        self.assertEqual(calls, ['guard', 'unguard'])

    def test_another_lanes_host_is_refused(self):
        done, _ = self.guard('other')
        self.assertEqual((done.returncode, done.stdout), (3, ''))

    def test_the_callers_own_host_and_one_not_on_the_board_run(self):
        for state in ('mine', 'none'):
            with self.subTest(state=state):
                done, calls = self.guard(state)
                self.assertEqual((done.returncode, done.stdout), (0, 'ran\n'), done.stderr)
                self.assertEqual('unguard' in calls, state == 'mine')

    def test_the_push_check_may_lock_the_free_host_it_picked(self):
        done, calls = self.guard('taken', may_take='1')
        self.assertEqual((done.returncode, done.stdout), (0, 'ran\n'), done.stderr)
        self.assertEqual(calls[-1], 'unguard')


class RootSuiteCachesTest(unittest.TestCase):
    def test_root_tests_write_nothing_into_the_callers_go_caches_or_home(self):
        text = (TOOLS / 'cli-root-tests.sh').read_text()
        run = text[text.index('sudo -H env'):]
        for setting in ('GOCACHE=/tmp/pb-root-gocache', 'GOPATH=/tmp/pb-root-gopath',
                        'GOMODCACHE=/tmp/pb-root-gopath/pkg/mod', 'GOPROXY="file://$userdownloads,$proxy"'):
            self.assertIn(setting, run)
        self.assertNotIn('GOMODCACHE="$(go env GOMODCACHE)"', text)


if __name__ == '__main__':
    unittest.main()
