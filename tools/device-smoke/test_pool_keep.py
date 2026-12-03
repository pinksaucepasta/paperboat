"""`<pool>.sh keep N` keeps N runners up without duplicate requests or touching held ones (mocks only)."""
import json
import os
import pathlib
import re
import signal
import subprocess
import tempfile
import time
import unittest

HERE = pathlib.Path(__file__).resolve().parent
# ssh stub: the jump host answers `ss -ltnH` from the file STUB_UP.
SSH = '''#!/bin/bash
case "$*" in *"ss -ltnH"*) [ ! -e "$STUB_UP.fail" ] || exit 255; cat "$STUB_UP"; exit 0 ;; esac
case "$*" in *" true"|*"cmd /c exit 0") [ -z "${STUB_SSH_DEAD:-}" ] || exit 255 ;; esac
cat > /dev/null 2>&1 || true
'''
# gh stub: STUB_GH is a JSON file {"runs": {repository: [run]}, "broken": [repository], "owners": {repository: owner}};
# "own" is the unset GH_REPO, its owner "main"; another repository's owner is the part before its slash unless given.
GH = '''#!/usr/bin/env python3
import json, os, re, sys
state = json.load(open(os.environ['STUB_GH']))
repo, args = os.environ.get('GH_REPO', 'own'), sys.argv[1:]
if repo == 'own' and not os.getcwd().startswith(os.environ['STUB_CHECKOUT']):
    sys.exit('failed to run git: fatal: not a git repository')
open(os.environ['STUB_LOG'] + '.repos', 'a').write(repo + '\\n')  # every repository asked anything
line = ' '.join(args)
dispatched = ' workflow run ' in open(os.environ['STUB_LOG']).read()
state['runs'] = {r: [x for x in runs if dispatched or not x.get('after_dispatch')] for r, runs in state['runs'].items()}
if args[:2] in (['workflow', 'run'], ['run', 'cancel']):
    open(os.environ['STUB_LOG'], 'a').write(f'{repo} {line}\\n')
elif repo in state.get('broken', []):
    sys.exit('HTTP 502')
elif args[:2] == ['run', 'list']:
    for run in state['runs'].get(repo, []):
        # with --status the caller asks for bare ids (macpool.sh pending)
        print(run['id'] if '--status' in args else f"{run['id']}|{run.get('title', 'pool')}")
elif args[:2] == ['api', 'repos/{owner}/{repo}'] and '.default_branch' in args:  # pool_ref (REST, not GraphQL)
    print('main')
elif args[:2] == ['api', 'repos/{owner}/{repo}']:
    owner = state.get('owners', {}).get(repo, 'main' if repo == 'own' else repo.split('/')[0])
    print(f'{owner} {owner}/{repo.replace("/", "-")}')
elif args[0] == 'api' and 'labels' in line and 'created_at' not in line:  # the main owner's running and queued jobs
    wanted = int(re.search(r'runs/(\d+)/jobs', line).group(1))
    for run in state['runs'].get(repo, []):
        if run['id'] == wanted:
            for job in run['jobs']:
                if job[1] in ('in_progress', 'queued'):
                    labels = run.get('labels', 'macos-15' if job[0].startswith('macpool') else 'ubuntu-latest')
                    print('|'.join([job[0], job[1], labels]))
elif args[0] == 'api':
    wanted = int(re.search(r'runs/(\\d+)/jobs', line).group(1))
    for run in state['runs'].get(repo, []):
        if run['id'] == wanted:
            for job in run['jobs']:
                if 'labels' in line:
                    job = job + [run.get('labels', 'ubuntu-latest')]
                print('|'.join(job))
'''
BOARD = '#!/bin/bash\ncat "$STUB_BOARD"\n'
CLEANUP = '#!/bin/bash\necho "cleanup $*" >> "$STUB_LOG"\necho "would revoke 0 machine(s)"\n'


def ago(minutes):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(time.time() - minutes * 60))


def job(pool, slot, status='in_progress', age=1):
    return [f'{pool}-{slot}', status, ago(age), ago(age) if status == 'in_progress' else '']


class Env:
    def __init__(self, test, named_ranges=True):
        self.dir = tempfile.TemporaryDirectory()
        test.addCleanup(self.dir.cleanup)
        root = pathlib.Path(self.dir.name)
        self.home, self.bin = root / 'home', root / 'bin'
        (self.home / '.ssh').mkdir(parents=True)
        conf = self.home / '.config' / 'paperboat-dev'
        conf.mkdir(parents=True)
        (self.home / '.ssh' / 'winpool_controller').write_text('k')
        if named_ranges:
            for name, repo, slots in (('winpool-gh', 'b/r', '21-40'), ('linuxpool-org-gh', 'c/r', '41-60')):
                (conf / f'{name}.repo').write_text(repo)
                (conf / f'{name}.slots').write_text(slots)
        self.bin.mkdir()
        for name, body in (('ssh', SSH), ('gh', GH), ('board', BOARD), ('cleanup', CLEANUP)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.up_file, self.gh_file, self.board_file = root / 'up', root / 'gh.json', root / 'board.txt'
        self.log, self.keep_log = root / 'calls', root / 'keep.log'
        self.log.touch()
        self.up()
        self.github({})
        self.board_file.write_text('')

    def up(self, *slots, base=22400):
        self.up_file.write_text(''.join(f'127.0.0.1:{base + n} \n' for n in slots))

    def github(self, runs, broken=(), owners=None):
        self.gh_file.write_text(json.dumps({'runs': runs, 'broken': list(broken), 'owners': owners or {}}))

    def claims(self, pool='linuxpool'):
        path = self.home / '.ssh' / f'{pool}-claims'
        path.mkdir(exist_ok=True)
        return path

    def claim(self, slot, owner, age_min=60, pool='linuxpool'):
        path = self.claims(pool) / str(slot)
        path.write_text(owner + '\n')
        then = time.time() - age_min * 60
        os.utime(path, (then, then))

    def lease(self, slot, age_min, hours, pool='linuxpool'):
        (self.claims(pool) / f'{slot}.lease').write_text(f'{int(time.time() - age_min * 60)} {hours}\n')

    def env(self, **extra):
        base = dict(os.environ, HOME=str(self.home), PATH=f'{self.bin}:{os.environ["PATH"]}', WINPOOL_JUMP='jump',
                    STUB_UP=str(self.up_file), STUB_GH=str(self.gh_file), STUB_BOARD=str(self.board_file),
                    STUB_LOG=str(self.log), PB_RUNNER=str(self.bin / 'board'), POOL_KEEP_LOG=str(self.keep_log),
                    STUB_CHECKOUT=str(HERE.parents[1]),
                    POOL_REVOKE_CMD=str(self.bin / 'cleanup'), POOL_KEEP_SHARED_OWNER='/shared', POOL_KEEP_SWEEP='0',
                    POOL_KEEP_GRACE='0', POOL_KEEP_MAIN_TTL='0')
        base.pop('GH_REPO', None)
        return {**base, **extra}

    def run(self, *args, pool='linuxpool', cwd=None, **extra):
        return subprocess.run(['bash', str(HERE / f'{pool}.sh'), *args], env=self.env(**extra), capture_output=True,
                              text=True, timeout=60, cwd=cwd)

    def once(self, test, n, pool='linuxpool', **extra):
        """One round: with no holder and no idle time keep exits after it."""
        done = self.run('keep', str(n), pool=pool, POOL_KEEP_IDLE='0', **extra)
        test.assertEqual(done.returncode, 0, done.stderr)
        test.assertIn('keep exited: no runner had a holder', done.stderr)
        return done

    def started(self):
        """(repository, slot) of every dispatch."""
        return [(c.split()[0], int(c.split('slots=')[1].split()[0])) for c in self.log.read_text().splitlines() if ' workflow run ' in c]

    def sweeps(self):
        """The slots of every record cleanup that covered more than the slots of a dispatch."""
        found = []
        for call in self.log.read_text().splitlines():
            words = call.split()
            slots = [int(b) for a, b in zip(words, words[1:]) if a == '--slot']
            if words[0] == 'cleanup' and len(slots) > 3:
                found.append(slots)
        return found

    def cancelled(self):
        return [int(c.split()[-1]) for c in self.log.read_text().splitlines() if ' run cancel ' in c]


class KeepTest(unittest.TestCase):
    def setUp(self):
        self.env = Env(self)

    def test_new_runners_are_spread_over_the_ranges_one_run_each(self):
        self.env.once(self, 4)
        self.assertEqual(self.env.started(), [('own', 1), ('b/r', 40), ('c/r', 60), ('own', 2)])
        self.assertEqual((self.env.claims() / '40').read_text().strip(), 'pool-keep')
        self.assertEqual((self.env.claims() / '40.lease').read_text().split()[1], '5')
        log = self.env.keep_log.read_text().splitlines()
        self.assertEqual(sum(' linuxpool start slot=' in line for line in log), 4, log)

    def test_a_slot_github_still_has_a_job_for_is_never_dispatched_and_counts(self):
        self.env.github({'own': [{'id': 1, 'jobs': [job('linuxpool', 1, 'queued'), job('linuxpool', 2, 'pending')]}],
                         'b/r': [{'id': 2, 'jobs': [job('linuxpool', 40)]}]})
        self.env.once(self, 5)
        slots = [s for _, s in self.env.started()]
        self.assertEqual(len(slots), 2, slots)
        self.assertFalse({1, 2, 40} & set(slots), slots)

    def test_a_second_round_does_not_ask_again(self):
        self.env.once(self, 3)
        self.env.once(self, 3)  # GitHub lists nothing yet; the dispatch notes stop a second request
        self.assertEqual(len(self.env.started()), 3)

    def test_only_a_lease_about_to_end_is_replaced(self):
        self.env.up(1, 2)
        self.env.github({'own': [{'id': 1, 'jobs': [job('linuxpool', 1, age=280)]},
                                 {'id': 2, 'jobs': [job('linuxpool', 2, age=200)]}]})
        self.env.once(self, 2)
        self.assertEqual(len(self.env.started()), 1)
        self.assertNotIn(self.env.started()[0][1], (1, 2))
        self.assertRegex(self.env.keep_log.read_text(), 'linuxpool-1 lease ends in (19|20) min')

    def switch_off_the_default_account(self):
        conf = self.env.home / '.config' / 'paperboat-dev'
        (conf / 'linuxpool-gh.repo').write_text('x/gone')
        (conf / 'linuxpool-gh.token').write_text('t')
        (conf / 'linuxpool-gh.off').write_text('')

    def asked(self):
        return set(pathlib.Path(str(self.env.log) + '.repos').read_text().split())

    def test_a_switched_off_account_is_never_asked_and_never_stops_a_round(self):
        self.switch_off_the_default_account()
        for pool, top in (('linuxpool', 20), ('macpool', 5)):
            with self.subTest(pool=pool):
                self.env.log.write_text('')
                self.env.github({}, broken=['x/gone'])  # it would answer 404
                self.env.once(self, 3, pool=pool, POOL_KEEP_SWEEP='600')  # macpool's cleanup lists queued runs too
                self.assertEqual(len(self.env.started()), 3, self.env.keep_log.read_text())
                self.assertFalse([s for _, s in self.env.started() if s <= top], self.env.started())
        self.assertNotIn('x/gone', self.asked())
        done = self.env.run('start', '1', '1')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('switched off', done.stderr)
        self.assertNotIn('x/gone', self.asked())
        self.assertNotIn(('own', 1), self.env.started())  # no other repository stands in for it

    def floor(self, text, pool='linuxpool'):
        (self.env.home / '.config' / 'paperboat-dev' / f'{pool}.caps').write_text(text)

    def test_a_free_floor_is_kept_besides_held_hosts_and_keep_stays_when_idle(self):
        self.floor('free 3\n')
        self.env.up(1, 2)
        self.env.github({'own': [{'id': 1, 'jobs': [job('linuxpool', 1)]}, {'id': 2, 'jobs': [job('linuxpool', 2)]}]})
        self.env.board_file.write_text('linuxpool-1 up held 30m lane: a\nlinuxpool-2 up held 30m lane: b\n')
        status = self.one_round(1)
        self.assertIn('target=1 want=5 fresh=2', status)
        self.assertEqual(len(self.env.started()), 3, self.env.started())

    def test_static_free_hosts_count_towards_the_linux_floor(self):
        self.floor('free 3\n')
        self.env.board_file.write_text('az-eas-1 up FREE\npbvm2 up FREE\naz-eas-2 up held 5m lane: x\n')
        status = self.one_round(1)
        self.assertIn('free-floor=3 static-free=2', status)
        self.assertEqual(len(self.env.started()), 1, self.env.started())

    def one_round(self, n):
        """Runs keep until its first status line, with no idle time allowed; it must still be running then."""
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', str(n)],
                                env=self.env.env(POOL_KEEP_IDLE='0', POOL_KEEP_INTERVAL='30'),
                                stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.addCleanup(proc.wait)
        self.addCleanup(proc.kill)
        deadline = time.time() + 40
        while time.time() < deadline:
            text = self.env.keep_log.read_text() if self.env.keep_log.exists() else ''
            lines = [line for line in text.splitlines() if ' status ' in line]
            if lines:
                time.sleep(1)
                self.assertIsNone(proc.poll(), self.env.keep_log.read_text())
                return lines[0]
            time.sleep(0.2)
        self.fail('no status line: ' + text)

    def test_a_capped_range_gets_no_more_than_its_jobs(self):
        (self.env.home / '.config' / 'paperboat-dev' / 'linuxpool.caps').write_text('winpool-gh 2')  # no newline
        self.env.github({'b/r': [{'id': 5, 'jobs': [job('linuxpool', 40, 'queued', age=2)]}]})
        self.env.once(self, 8)
        self.assertEqual(len(self.on_main(('b/r',))), 1, self.env.started())  # one waits already
        self.assertEqual(len(self.env.started()), 7)

    def test_windows_can_be_capped_by_its_own_range(self):
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool.caps').write_text('- 4\n')
        self.env.once(self, 14, pool='winpool')  # 4 on the capped range, all 7 slots of the main repository
        self.assertEqual(sorted(s for r, s in self.env.started() if r != 'own'), [1, 2, 3, 4])
        self.assertEqual(sorted(s for r, s in self.env.started() if r == 'own'), list(range(6, 13)))

    def note(self, slot):
        at, hours = (self.env.claims() / f'{slot}.lease').read_text().split()
        return int(at) + int(hours) * 3600 - time.time(), int(hours)

    def test_the_dispatch_note_of_an_up_runner_follows_its_job(self):
        self.env.up(1, 2, 3)
        self.env.lease(1, 310, 5)  # the job queued 280 min: by the note the lease is over
        (self.env.claims() / '3.lease').write_text(f'{int(time.time()) - 5} 2\n')  # a dispatch just made: kept
        self.env.github({'own': [{'id': n, 'title': f'linuxpool {n} (5h)', 'jobs': [job('linuxpool', n, age=30)]}
                                 for n in (1, 2, 3)]})  # slot 2 has no note at all
        self.env.once(self, 3)
        for slot in (1, 2):
            with self.subTest(slot=slot):
                left, hours = self.note(slot)
                self.assertEqual(hours, 5)
                self.assertAlmostEqual(left, 270 * 60, delta=120)
                claims = self.env.claims()
                self.assertFalse((claims / f'{slot}.lease').stat().st_mtime_ns > (claims / f'{slot}.end').stat().st_mtime_ns)
        self.assertEqual(self.note(3)[1], 2)

    def test_a_runner_with_under_an_hour_left_does_not_count(self):
        self.env.up(1, 2)  # 50 and 65 minutes left: only the second can still take a golden cell
        self.env.github({'own': [{'id': 1, 'title': 'linuxpool 1 (5h)', 'jobs': [job('linuxpool', 1, age=250)]},
                                 {'id': 2, 'title': 'linuxpool 2 (5h)', 'jobs': [job('linuxpool', 2, age=235)]}]})
        self.env.once(self, 2)
        self.assertEqual(len(self.env.started()), 1)
        self.assertRegex(self.env.keep_log.read_text(), 'linuxpool-1 lease ends in (49|50) min')

    def test_lease_length_comes_from_the_run_title_then_the_dispatch_note(self):
        self.env.up(1, 2)
        self.env.lease(2, 40, 1)  # matches the job below: a 1 h lease with 20 min left
        self.env.github({'own': [{'id': 1, 'title': 'linuxpool 1 (1h)', 'jobs': [job('linuxpool', 1, age=40)]},
                                 {'id': 2, 'jobs': [job('linuxpool', 2, age=40)]}]})
        self.env.once(self, 2)
        self.assertEqual(len(self.env.started()), 2)

    def test_a_replacement_already_queued_behind_a_runner_counts(self):
        self.env.up(1)
        self.env.github({'own': [{'id': 1, 'jobs': [job('linuxpool', 1, age=290)]},
                                 {'id': 2, 'jobs': [job('linuxpool', 1, 'pending')]}]})
        self.env.once(self, 1)
        self.assertEqual(self.env.started(), [])

    def test_a_silent_runner_with_a_running_job_is_never_cancelled_and_is_made_up_elsewhere(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, age=30)]},
                                 {'id': 8, 'jobs': [job('linuxpool', 1, 'pending')]}]})
        self.env.once(self, 1)
        self.assertEqual((self.env.cancelled(), self.env.started()), ([], [('own', 2)]))
        self.assertIn('linuxpool-1 is down, its job still runs: not cancelled', self.env.keep_log.read_text())

    def test_a_run_whose_job_started_after_the_round_began_is_not_cancelled(self):
        # the second look at the run's jobs (right before the cancel) finds it running
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=25)]}]})
        self.assertIn("'|'.join(job)", GH)  # what the replacement below changes
        (self.env.bin / 'gh').write_text(GH.replace(
            "    wanted = int", "    seen = os.environ['STUB_GH'] + '.api'\n"
            "    again = os.path.exists(seen)\n    open(seen, 'a').close()\n    wanted = int").replace(
            "'|'.join(job)", "'|'.join([job[0], 'in_progress' if again else job[1]] + job[2:])"))
        self.env.once(self, 1)
        self.assertEqual(self.env.cancelled(), [])
        self.assertIn('run=7 not cancelled', self.env.keep_log.read_text())

    def test_a_slot_a_lane_took_after_the_round_began_is_not_cancelled(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=25)]}]})
        # free at the first look at the board, held at the one right before the cancel
        (self.env.bin / 'board').write_text(
            '#!/bin/bash\n[ ! -e "$STUB_BOARD.seen" ] || echo "linuxpool-1 down held 30m lane: x"\n: > "$STUB_BOARD.seen"\n')
        self.env.once(self, 1)
        self.assertEqual(self.env.cancelled(), [])
        self.assertIn('run=7 not cancelled', self.env.keep_log.read_text())

    def test_held_runners_are_made_up_for_45_minutes_early_even_past_a_small_target(self):
        self.env.up(1, 2, 3)
        # 1 is held and ends in 40 min; 2 is free and ends in 40 min; 3 is held and fresh
        self.env.github({'own': [{'id': n, 'title': 'linuxpool (5h)', 'jobs': [job('linuxpool', n, age=age)]}
                                 for n, age in ((1, 260), (2, 260), (3, 10))]})
        self.env.board_file.write_text('linuxpool-1 up held 50m lane: long run | lease ends 21:00 IST (40m left)\n'
                                       'linuxpool-3 up held 50m lane: other\n')
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_LEAD='1800'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: (self.env.claims() / 'keep.status').exists())
        self.env.run('keep', 'stop')
        proc.wait(timeout=30)
        log = self.env.keep_log.read_text()
        # 2 (fresh for 30 min lead) and 3 count: two are held, so nothing is missing yet
        self.assertEqual(self.env.started(), [], log)
        self.assertRegex(log, r'expiring linuxpool-1: lease ends \d\d:\d\d IST, holder: lane: long run\n')
        self.assertNotIn('expiring linuxpool-2', log)
        self.assertIn('status target=1 want=2 fresh=2', log)
        self.env.up(1, 3)
        self.env.github({'own': [{'id': n, 'title': 'linuxpool (5h)', 'jobs': [job('linuxpool', n, age=age)]}
                                 for n, age in ((1, 260), (3, 10))]})
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_LEAD='1800'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: len(self.env.started()) == 1)
        self.env.run('keep', 'stop')
        proc.wait(timeout=30)
        self.assertEqual(len(self.env.started()), 1)

    def test_lease_end_and_dead_slots_are_left_for_the_runner_board(self):
        self.env.up(1)
        self.env.github({'own': [{'id': 1, 'title': 'linuxpool 1 (5h)', 'jobs': [job('linuxpool', 1, age=60)]},
                                 {'id': 8, 'jobs': [job('linuxpool', 3, 'queued', age=2)]}]})
        self.env.once(self, 3)
        claims = self.env.claims()
        self.assertAlmostEqual(int((claims / '1.end').read_text()), time.time() + 240 * 60, delta=120)
        self.assertTrue((claims / '4.dead').read_text().strip())  # down, no job, none asked for
        for alive in (1, 3):
            self.assertFalse((claims / f'{alive}.dead').exists())
        status = (claims / 'keep.status').read_text()
        # with no second account "default" and "own" are one repository: its runs count once, under the first
        self.assertRegex(status, r'^\d\d:\d\d IST target=3 want=3 fresh=\d+ coming=\d+ held=0 queued: default=1\(oldest 2m\) ')
        self.assertRegex(status, r' own=0$')
        self.env.up(1, 4)
        self.env.once(self, 2)
        self.assertEqual((claims / '4.dead').read_text(), '')  # it is back

    def test_a_signal_without_keep_stop_and_a_failed_command_are_logged_and_exit_non_zero(self):
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: (self.env.claims() / 'keep.status').exists())
        proc.send_signal(signal.SIGTERM)
        self.assertEqual(proc.wait(timeout=30), 1)
        self.assertIn('keep exited: got SIGTERM without keep stop', self.env.keep_log.read_text())
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: self.env.keep_log.read_text().count('keep started') == 2)
        (self.env.claims() / 'keep.target').write_text('1 5')  # no newline: `read` fails and errexit ends the shell
        self.assertNotEqual(proc.wait(timeout=30), 0)
        self.assertRegex(self.env.keep_log.read_text(), r'keep died: exit status 1, last failed command: pool_keep\.sh:\d+: read ')

    def test_a_silent_runner_gets_a_grace_period(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, age=30)]}]})
        self.env.once(self, 1, POOL_KEEP_GRACE='600')
        self.assertEqual((self.env.cancelled(), self.env.started()), ([], []))

    def test_a_held_runner_is_never_cancelled(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, age=30)]}]})
        for held in ('board', 'claim'):
            with self.subTest(held=held):
                self.env.board_file.write_text('linuxpool-1 down held 30m lane: x\n' if held == 'board' else '')
                if held == 'claim':
                    self.env.claim(1, '/work/a')
                proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                        stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='0'))
                time.sleep(4)
                self.assertIsNone(proc.poll(), 'keep exited although a runner had a holder')
                proc.send_signal(signal.SIGTERM)
                proc.wait(timeout=30)
                self.assertEqual(self.env.cancelled(), [])
                self.assertNotIn(1, [s for _, s in self.env.started()])

    def plain(self, **extra):
        return self.env.env(**extra)

    def test_a_run_with_a_healthy_sibling_is_not_cancelled(self):
        self.env.up(2)
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, age=30), job('linuxpool', 2, age=30)]}]})
        self.env.once(self, 2)
        self.assertEqual(self.env.cancelled(), [])
        self.assertEqual(len(self.env.started()), 1)

    def test_many_silent_runners_at_once_change_nothing(self):
        self.env.github({'own': [{'id': 7 + n, 'jobs': [job('linuxpool', n, age=30)]} for n in (1, 2, 3)]})
        self.env.once(self, 5)
        self.assertEqual((self.env.cancelled(), self.env.started()), ([], []))
        self.assertIn('3 runners are silent and only 0 answer', self.env.keep_log.read_text())

    def test_a_run_shared_with_an_unmanaged_slot_stays_says_why_and_is_made_up_elsewhere(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 5, 'queued', age=200),
                                                    job('linuxpool', 17, 'queued', age=200)]}]})
        self.env.once(self, 1, POOL_KEEP_SLOTS='17 18')
        self.assertEqual(self.env.cancelled(), [])
        self.assertEqual(self.env.started(), [('own', 18)])
        self.assertRegex(self.env.keep_log.read_text(), r'run=7 stays \(slot 17 queued .*its slots 5 are')

    def test_a_long_queued_request_moves_to_a_range_with_room(self):
        self.env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=25)]}]})
        self.env.once(self, 1)
        self.assertEqual(self.env.cancelled(), [7])
        self.assertEqual(self.env.started(), [('b/r', 40)])

    def test_a_long_queued_request_stays_when_there_is_nowhere_better(self):
        env = Env(self, named_ranges=False)
        env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=25)]}]})
        env.once(self, 1)
        self.assertEqual((env.cancelled(), env.started()), ([], []))

    def test_an_abandoned_request_is_replaced_even_with_nowhere_better(self):
        env = Env(self, named_ranges=False)
        env.github({'own': [{'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=200)]}]})
        env.once(self, 1)
        self.assertEqual(env.cancelled(), [7])
        self.assertEqual(env.started(), [('own', 2)])

    def test_cancelling_the_older_of_two_requests_on_a_slot_adds_none(self):
        env = Env(self, named_ranges=False)
        env.github({'own': [{'id': 8, 'jobs': [job('linuxpool', 1, 'pending', age=5)]},
                            {'id': 7, 'jobs': [job('linuxpool', 1, 'queued', age=200)]}]})
        env.once(self, 2)  # one counts as on its way; one more is missing
        self.assertEqual(env.cancelled(), [7])
        self.assertEqual(env.started(), [('own', 2)])

    def test_claims_of_the_shared_checkout_are_not_holders_and_up_slots_lose_the_keep_claim(self):
        self.env.up(1, 2)
        self.env.claim(1, '/shared')
        self.env.claim(2, 'pool-keep')
        self.env.once(self, 2)
        self.assertFalse((self.env.claims() / '2').exists())
        self.assertEqual((self.env.claims() / '1').read_text().strip(), '/shared')
        self.assertEqual(self.env.started(), [])

    def test_a_slot_started_by_someone_else_minutes_ago_is_left_alone(self):
        self.env.claim(1, '/work/a', age_min=5)
        self.env.once(self, 1)
        self.assertNotIn(1, [s for _, s in self.env.started()])

    def test_nothing_is_started_when_the_pool_cannot_be_read(self):
        for what in ('own', 'b/r', 'jump'):
            with self.subTest(what=what):
                self.env.github({}, broken=[] if what == 'jump' else [what])
                if what == 'jump':
                    pathlib.Path(str(self.env.up_file) + '.fail').touch()
                proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '2'], stdout=subprocess.DEVNULL,
                                        stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='0'))
                time.sleep(3)
                proc.send_signal(signal.SIGTERM)
                proc.wait(timeout=30)
                self.assertEqual(self.env.started(), [])
        self.assertEqual(self.env.keep_log.read_text().count('cannot read the jump host'), 1)  # said once, not per round

    def test_second_keep_changes_the_target_and_stop_ends_the_first(self):
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL, env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='600'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: len(self.env.started()) == 1)
        done = self.env.run('keep', '3')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn(f'keep already runs as pid {proc.pid} ', done.stderr)
        self.assertIn('not starting a second one; target set to 3', done.stderr)
        self.wait_for(lambda: len(self.env.started()) == 3)
        done = self.env.run('keep', 'stop')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(proc.wait(timeout=10), 0)
        self.assertIn('keep exited: stopped', self.env.keep_log.read_text())
        self.assertIn('not running', self.env.run('keep', 'stop').stdout)

    def wait_for(self, cond):
        deadline = time.time() + 20
        while not cond():
            self.assertLess(time.time(), deadline)
            time.sleep(0.2)

    def test_it_exits_by_itself_after_the_idle_time(self):
        begun = time.time()
        done = self.env.run('keep', '1', POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='3')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertGreaterEqual(time.time() - begun, 2)
        self.assertIn('keep exited: no runner had a holder', done.stderr)
        self.assertEqual(len(self.env.started()), 1)

    def test_it_never_stops_or_releases_a_runner_and_slots_can_be_limited(self):
        self.env.up(5)
        self.env.claim(5, '/shared')
        self.env.once(self, 3, POOL_KEEP_SLOTS='7 22')
        self.assertEqual(sorted(s for _, s in self.env.started()), [7, 22])
        self.assertIn('short by 1 of 3', self.env.keep_log.read_text())
        self.assertTrue((self.env.claims() / '5').exists())

    def test_bad_arguments_and_a_lease_shorter_than_the_lead_are_refused(self):
        for args, extra in ((['keep'], {}), (['keep', '0'], {}), (['keep', '81'], {}), (['keep', '2', '6'], {}),
                            (['keep', '2', '1'], {'POOL_KEEP_LEAD': '3600'})):
            with self.subTest(args=args):
                self.assertNotEqual(self.env.run(*args, **extra).returncode, 0)
        self.assertEqual(self.env.started(), [])

    def test_records_are_cleaned_when_keep_starts_and_when_it_exits(self):
        self.env.up(1)
        self.env.once(self, 1, POOL_KEEP_SWEEP='600')
        self.assertEqual(len(self.env.sweeps()), 2, self.env.log.read_text())
        for slots in self.env.sweeps():
            self.assertEqual(slots, list(range(2, 81)))  # never the runner that is up
        log = self.env.keep_log.read_text()
        self.assertLess(log.index('record cleanup (start)'), log.index('record cleanup (exit)'))
        self.assertLess(log.index('record cleanup (exit)'), log.index('keep exited'))

    def test_records_are_cleaned_when_keep_is_stopped(self):
        self.env.up(1)
        proc = subprocess.Popen(['bash', str(HERE / 'linuxpool.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                stderr=subprocess.DEVNULL,
                                env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='600', POOL_KEEP_SWEEP='600'))
        self.addCleanup(proc.kill)
        self.wait_for(lambda: 'status target=1' in (self.env.keep_log.read_text() if self.env.keep_log.exists() else ''))
        self.assertEqual(len(self.env.sweeps()), 1)
        self.assertEqual(self.env.run('keep', 'stop').returncode, 0)
        self.assertEqual(proc.wait(timeout=10), 0)
        self.assertEqual(len(self.env.sweeps()), 2)
        log = self.env.keep_log.read_text()
        self.assertLess(log.index('record cleanup (exit)'), log.index('keep exited: stopped'))

    def test_an_unreachable_jump_host_never_makes_cleanup_revoke_live_runners(self):
        pathlib.Path(str(self.env.up_file) + '.fail').touch()
        for pool in ('linuxpool', 'macpool', 'winpool'):
            with self.subTest(pool=pool):
                self.env.log.write_text('')
                proc = subprocess.Popen(['bash', str(HERE / f'{pool}.sh'), 'keep', '1'], stdout=subprocess.DEVNULL,
                                        stderr=subprocess.DEVNULL,
                                        env=self.plain(POOL_KEEP_INTERVAL='1', POOL_KEEP_IDLE='600', POOL_KEEP_SWEEP='600'))
                self.addCleanup(proc.kill)
                time.sleep(3)
                proc.send_signal(signal.SIGTERM)
                proc.wait(timeout=30)
                self.assertNotIn('cleanup', self.env.log.read_text())  # neither at the start nor at the exit
                self.assertNotEqual(self.env.run('sweep', pool=pool).returncode, 0)
                self.assertNotIn('cleanup', self.env.log.read_text())

    def test_adopt_takes_a_runner_keep_started(self):
        self.env.up(3)
        self.env.claim(3, 'pool-keep')
        done = self.env.run('adopt', '3', LINUXPOOL_OWNER='/work/a')
        self.assertEqual(done.stdout.split(), ['linuxpool-3'], done.stderr)

    def three_mac_owners(self):
        conf = self.env.home / '.config' / 'paperboat-dev'
        (conf / 'linuxpool-gh.repo').write_text('a/r')
        (conf / 'linuxpool-gh.token').write_text('t')

    def dispatched(self):
        """(repository, slots) of every workflow run."""
        return [(c.split()[0], c.split('slots=')[1].split()[0]) for c in self.env.log.read_text().splitlines()
                if ' workflow run ' in c]

    def test_fifteen_macs_are_five_on_each_of_three_owners(self):
        self.three_mac_owners()
        self.env.once(self, 15, pool='macpool')  # the third is the main owner: it keeps 2 of its 5 free
        owners = {}
        for repo, slot in self.env.started():
            owners.setdefault(repo, []).append(slot)
        self.assertEqual({r: sorted(s) for r, s in owners.items()},
                         {'a/r': [1, 2, 3, 4, 5], 'b/r': [6, 7, 8, 9, 10], 'own': [11, 12, 13]})
        self.assertIn('short by 2 of 15: no slot is free to start (nothing more is requested on the main owner',
                      self.env.keep_log.read_text())

    def ci(self, count, labels='ubuntu-latest', status='queued', run=100):
        return {'id': run, 'labels': labels, 'jobs': [[f'ci-{run}-{n}', status, ago(1), ''] for n in range(count)]}

    def on_main(self, repos=('own',)):
        return [slot for repo, slot in self.env.started() if repo in repos]

    def usage(self):
        return (self.env.home / '.ssh' / 'main-owner.usage').read_text()

    def test_the_main_owner_is_filled_but_not_past_its_limit_across_its_repositories(self):
        # "own" and c/r belong to the main owner: 10 CI jobs in one, 9 in the other, leave room for one runner
        (self.env.home / '.config' / 'paperboat-dev' / 'linuxpool-org-gh.repo').write_text('c/r')
        self.env.github({'own': [self.ci(10)], 'c/r': [self.ci(9, status='in_progress', run=101)]}, owners={'c/r': 'main'})
        self.env.once(self, 6)
        self.assertEqual(len(self.on_main(('own', 'c/r'))), 1, self.env.started())
        self.assertEqual(len(self.env.started()), 6)  # the rest goes to the other owner
        self.assertRegex(self.usage(), r'^main owner 20/20 jobs, 0/5 macOS \(as of \d\d:\d\d IST\)$')

    def test_a_full_main_owner_gets_no_request_and_the_pool_is_short(self):
        env = Env(self, named_ranges=False)
        env.github({'own': [self.ci(20)]})
        env.once(self, 2)
        self.assertEqual(env.started(), [])
        self.assertIn('main owner 20/20 jobs, 0/5 macOS', env.keep_log.read_text())

    def test_the_main_owner_keeps_two_macs_free_and_self_hosted_jobs_do_not_count(self):
        self.three_mac_owners()
        self.env.github({'own': [self.ci(2, 'macos-latest'), self.ci(30, 'self-hosted,linux', run=101)]})
        self.env.once(self, 15, pool='macpool')
        self.assertEqual(len(self.on_main()), 1, self.env.started())
        self.assertIn('main owner 3/20 jobs, 3/5 macOS', self.usage())

    def test_a_request_github_does_not_list_yet_counts_for_the_other_keeps(self):
        self.env.github({'own': [self.ci(19)]}, owners={'b/r': 'main'})
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool-gh.repo').write_text('b/r')
        self.env.once(self, 1)
        self.assertEqual(self.env.started(), [('own', 1)])
        self.env.once(self, 1, pool='winpool', POOL_KEEP_MAIN_TTL='600')  # its runs go to b/r, also the main owner's
        self.assertEqual(self.env.started(), [('own', 1)])
        self.assertIn('main owner 20/20 jobs', self.usage())

    def test_a_queued_request_is_not_moved_to_a_main_owner_without_room(self):
        self.env.up(1, base=22300)
        self.three_mac_owners()
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool-gh.repo').unlink()
        self.env.github({'own': [self.ci(20)], 'a/r': [{'id': 1, 'jobs': [job('macpool', 2, 'queued', age=40)]}]})
        self.env.once(self, 3, pool='macpool', POOL_KEEP_SLOTS='1 2 11 12')  # one short, and only the main owner has room
        self.assertEqual((self.env.cancelled(), self.env.started()), ([], []))

    def test_mac_start_dispatches_each_slot_to_its_owner(self):
        self.three_mac_owners()
        self.env.github({'b/r': [{'id': 9, 'jobs': [['macpool-6']]}]})  # queued there: never dispatched again
        done = self.env.run('start', '12', '1', pool='macpool', MACPOOL_OWNER='/work/a')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.dispatched(), [('a/r', '1,2,3,4,5'), ('b/r', '7,8,9,10'), ('own', '11,12,13')])
        self.assertEqual(done.stdout.split()[-1], 'macpool-13')
        ext = (self.env.home / '.ssh' / 'macpool-ext.conf').read_text()
        self.assertIn('Host macpool-15\n  Port 22315\n', ext)

    def test_mac_slots_of_a_missing_third_owner_are_not_started(self):
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool-gh.repo').unlink()
        done = self.env.run('start', '11', '1', pool='macpool', MACPOOL_OWNER='/work/a')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('only 10 of 30', done.stderr)

    def test_mac_and_windows_pools(self):
        # one Mac up and one queued: the third goes to the next owner (macpool) or the one Windows repository
        for pool, base, top, repo, slot in (('macpool', 22300, 15, 'b/r', 6), ('winpool', 22200, 14, 'own', 6)):
            with self.subTest(pool=pool):
                env = Env(self)
                env.up(1, base=base)
                env.github({'own': [{'id': 1, 'jobs': [job(pool, 2, 'queued', age=10)]}]})
                env.once(self, 3, pool=pool)
                self.assertEqual((env.started(), env.cancelled()), ([(repo, slot)], []))  # one up, one queued: one more
                self.assertNotEqual(env.run('keep', str(top + 1), pool=pool).returncode, 0)

    def test_a_mac_request_stuck_on_a_full_owner_moves_to_one_with_room(self):
        self.env.up(1, base=22300)
        self.env.github({'own': [{'id': 1, 'jobs': [job('macpool', 2, 'queued', age=40)]}]})
        self.env.once(self, 3, pool='macpool')
        self.assertEqual((self.env.started(), self.env.cancelled()), ([('b/r', 6), ('own', 11)], [1]))

    def blacksmith(self, pool, cap):
        self.switch_off_the_default_account()
        (self.env.home / '.config' / 'paperboat-dev' / f'{pool}.caps').write_text(cap)

    def dispatch_lines(self):
        return [c for c in self.env.log.read_text().splitlines() if ' workflow run ' in c]

    def test_keep_never_asks_for_a_blacksmith_runner_even_with_a_cap(self):
        for pool in ('linuxpool', 'macpool'):
            with self.subTest(pool=pool):
                self.env = Env(self)
                self.blacksmith(pool, 'bs 6\n')
                self.env.once(self, 12, pool=pool)
                self.assertTrue(self.dispatch_lines())
                self.assertFalse([c for c in self.dispatch_lines() if 'runner=' in c], self.dispatch_lines())

    def test_on_demand_linux_hosts_take_the_switched_off_accounts_slots(self):
        self.assertNotEqual(self.env.run('ondemand').returncode, 0)  # slots 1-20 are the linuxpool-gh account's
        self.switch_off_the_default_account()
        self.env.up(1)
        self.env.github({'own': [{'id': 4, 'labels': 'blacksmith-4vcpu-ubuntu-2404', 'jobs': [job('linuxpool', 2)]}]})
        done = self.env.run('ondemand', LINUXPOOL_OWNER='/work/a')
        self.assertEqual((done.returncode, done.stdout), (0, 'linuxpool-3\n'), done.stderr)
        self.assertEqual(self.dispatch_lines(),
                         ['own workflow run linuxpool.yml -f slots=3 -f hours=2 -f runner=blacksmith-4vcpu-ubuntu-2404 --ref main'])
        done = self.env.run('destroy', '2')
        self.assertEqual((done.returncode, self.env.cancelled()), (0, [4]), done.stderr)

    def test_a_blacksmith_linux_job_ends_when_idle(self):
        text = (HERE.parents[1] / '.github' / 'workflows' / 'linuxpool.yml').read_text()
        self.assertIn("IDLE_MINUTES: ${{ startsWith(inputs.runner, 'blacksmith') && '20' || '0' }}", text)
        self.assertIn('-E "$dir/sshd.log"', text)
        self.assertIn('&& ! idle; }', text)

    def ondemand(self, *args, **extra):
        return self.env.run('ondemand', *args, pool='macpool', MACPOOL_OWNER='/work/a', **extra)

    def test_an_on_demand_mac_takes_a_free_slot_for_two_hours_and_is_marked(self):
        self.switch_off_the_default_account()
        self.env.up(1, base=22300)
        self.env.github({'own': [{'id': 4, 'jobs': [job('macpool', 2, 'queued')]}]})  # one on its way there
        done = self.ondemand()
        self.assertEqual((done.returncode, done.stdout), (0, 'macpool-16\n'), done.stderr)
        self.assertEqual(self.dispatch_lines(),
                         ['own workflow run macpool.yml -f slots=16 -f hours=2 -f runner=blacksmith-6vcpu-macos-26 --ref main'])
        claims = self.env.claims('macpool')
        self.assertEqual((claims / '16').read_text().strip(), '/work/a')
        self.assertEqual((claims / '16.lease').read_text().split()[1], '2')
        self.assertAlmostEqual(int((claims / '16.ondemand').read_text()) - time.time(), 7200, delta=60)

    def test_on_demand_refuses_long_leases_and_a_switched_on_slot_owner(self):
        self.assertNotEqual(self.ondemand().returncode, 0)  # slots 1-5 are the linuxpool-gh account's
        self.switch_off_the_default_account()
        for hours in ('4', '5', '0'):
            self.assertNotEqual(self.ondemand(hours).returncode, 0)
        self.assertEqual(self.dispatch_lines(), [])

    def mac_run(self, run, slot, labels='blacksmith-6vcpu-macos-26', *more):
        return {'id': run, 'labels': labels, 'jobs': [job('macpool', s) for s in (slot, *more)]}

    def test_an_on_demand_mac_that_never_answers_is_cancelled(self):
        self.switch_off_the_default_account()
        self.env.github({'own': [dict(self.mac_run(11, 16), after_dispatch=True)]})
        done = self.ondemand(POOL_ONDEMAND_WAIT='0', STUB_SSH_DEAD='1')
        self.assertNotEqual(done.returncode, 0)
        self.assertEqual(done.stdout, '')
        self.assertIn('did not answer', done.stderr)
        self.assertEqual(self.env.cancelled(), [11])
        self.assertEqual((self.env.claims('macpool') / '16.ondemand').read_text(), '')

    def test_destroy_cancels_only_the_blacksmith_run_of_that_slot(self):
        self.switch_off_the_default_account()
        self.env.github({'own': [self.mac_run(11, 1), self.mac_run(12, 2), self.mac_run(13, 1, 'macos-latest'),
                                 self.mac_run(14, 1, 'blacksmith-6vcpu-macos-26', 3)]})
        self.env.claim(1, '/work/a', age_min=0, pool='macpool')
        done = self.env.run('destroy', '1', pool='macpool')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(self.env.cancelled(), [11])
        claim = self.env.claims('macpool') / '1'
        self.assertEqual(claim.read_text(), '')
        self.assertGreater(time.time() - claim.stat().st_mtime, 15 * 60)  # free for the next request

    def test_destroy_says_when_github_cannot_be_asked(self):
        self.switch_off_the_default_account()
        self.env.github({}, broken=['own'])
        done = self.env.run('destroy', '1', pool='macpool')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('may still be running', done.stderr)

    def test_a_blacksmith_mac_job_ends_when_idle(self):
        text = (HERE.parents[1] / '.github' / 'workflows' / 'macpool.yml').read_text()
        self.assertIn("IDLE_MINUTES: ${{ startsWith(inputs.runner, 'blacksmith') && '20' || '0' }}", text)
        self.assertIn('touch "$(dirname "$0")/last-ssh"', text)  # every login counts
        self.assertIn('&& ! idle; }', text)

    def test_keep_never_asks_for_a_blacksmith_windows_runner_even_with_a_cap(self):
        self.blacksmith('winpool', 'bs 10\n')
        self.env.once(self, 14, pool='winpool')
        self.assertTrue(self.dispatch_lines())
        self.assertFalse([c for c in self.dispatch_lines() if 'runner=' in c], self.dispatch_lines())
        self.assertFalse({13, 14} & {s for _, s in self.env.started()}, self.env.started())  # left for on demand

    def windows_run(self, run, slot, status='in_progress', labels='blacksmith-4vcpu-windows-2025', age=10):
        return {'id': run, 'labels': labels, 'title': f'winpool {slot} (2h)', 'jobs': [job('winpool', slot, status, age)]}

    def windows_ondemand(self, **extra):
        return self.env.run('ondemand', pool='winpool', WINPOOL_OWNER='/work/a', **extra)

    def test_an_on_demand_windows_runner_takes_the_reserved_slot_then_any_free_one(self):
        done = self.windows_ondemand()
        self.assertEqual((done.returncode, done.stdout), (0, 'winpool-15\n'), done.stderr)
        self.assertEqual(self.dispatch_lines(),
                         ['own workflow run winpool.yml -f slots=15 -f hours=2 -f runner=blacksmith-4vcpu-windows-2025 --ref main'])
        self.assertEqual((self.env.claims('winpool') / '15.lease').read_text().split()[1], '2')
        self.env.log.write_text('')
        self.env.up(13, 14, 12, *range(16, 31), base=22200)
        self.env.github({'b/r': [self.windows_run(5, 11, 'queued', 'windows-latest')]})  # on its way to 11
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool-gh.repo').write_text('b/r')
        done = self.windows_ondemand()  # 15 was just claimed, 16-30, 13, 14 and 12 are up, 11 has a request
        self.assertEqual(done.stdout, 'winpool-10\n', done.stderr)

    def test_no_on_demand_runner_without_a_free_slot_or_a_full_view(self):
        self.env.up(*range(1, 31), base=22200)
        done = self.windows_ondemand()
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('no free slot', done.stderr)
        self.env.up()
        self.env.github({}, broken=['own'])
        done = self.windows_ondemand()
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('nothing requested', done.stderr)
        self.assertEqual(self.dispatch_lines(), [])

    def test_a_windows_on_demand_runner_that_never_answers_is_cancelled(self):
        self.env.github({'own': [dict(self.windows_run(11, 15), after_dispatch=True)]})
        done = self.windows_ondemand(POOL_ONDEMAND_WAIT='0', STUB_SSH_DEAD='1')
        self.assertIn('did not answer', done.stderr)
        self.assertNotEqual(done.returncode, 0)
        self.assertEqual(self.env.cancelled(), [11])

    def test_windows_destroy_leaves_github_runners_alone(self):
        self.env.github({'own': [self.windows_run(11, 13), self.windows_run(12, 6, labels='windows-latest')]})
        for slot in ('13', '6'):
            self.assertEqual(self.env.run('destroy', slot, pool='winpool').returncode, 0)
        self.assertEqual(self.env.cancelled(), [11])

    def test_keep_neither_counts_nor_replaces_an_on_demand_runner(self):
        self.env.up(6, base=22200)
        self.env.github({'own': [self.windows_run(11, 6, age=100)]})  # 20 min left
        self.env.board_file.write_text('winpool-6 up held 30m lane: golden\n')
        done = self.env.run('keep', '2', pool='winpool', POOL_KEEP_IDLE='0')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(len(self.env.started()), 2, self.env.keep_log.read_text())  # held, yet not made up for
        self.assertNotIn(6, [s for _, s in self.env.started()])
        self.assertNotIn('expiring winpool-6', self.env.keep_log.read_text())

    def test_on_demand_and_destroy_work_from_outside_any_checkout(self):
        self.switch_off_the_default_account()
        for pool, slot in (('macpool', '16'), ('winpool', '15')):
            with self.subTest(pool=pool):
                outside = str(self.env.home)
                done = self.env.run('ondemand', pool=pool, cwd=outside)
                self.assertEqual((done.returncode, done.stdout), (0, f'{pool}-{slot}\n'), done.stderr)
                self.env.github({'own': [{'id': 11, 'labels': 'blacksmith-x', 'jobs': [job(pool, int(slot))]}]})
                done = self.env.run('destroy', slot, pool=pool, cwd=outside)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertIn('cancelled run 11', done.stdout)
                self.env.github({})

    def test_a_blacksmith_windows_job_ends_when_idle(self):
        text = (HERE.parents[1] / '.github' / 'workflows' / 'winpool.yml').read_text()
        self.assertIn("IDLE_MINUTES: ${{ startsWith(inputs.runner, 'blacksmith') && '20' || '0' }}", text)
        self.assertIn('-and -not (Idle) }', text)
        self.assertIn('Accepted publickey', text)

    def test_pool_workflows_take_the_blacksmith_label_and_default_to_github(self):
        for pool, default in (('macpool', 'macos-latest'), ('linuxpool', 'ubuntu-latest'), ('winpool', 'windows-latest')):
            text = (HERE.parents[1] / '.github' / 'workflows' / f'{pool}.yml').read_text()
            label = re.search(r'^BLACKSMITH_LABEL=(\S+)', (HERE / f'{pool}.sh').read_text(), re.M).group(1)
            self.assertIn(f'options: ["{default}", "{label}"]', text)
            self.assertIn(f"runs-on: ${{{{ inputs.runner || '{default}' }}}}", text)

    def test_windows_runs_go_to_its_own_repository(self):
        (self.env.home / '.config' / 'paperboat-dev' / 'winpool-gh.repo').write_text('w/r')
        self.env.once(self, 2, pool='winpool')
        self.assertEqual(self.env.started(), [('w/r', 1), ('own', 6)])  # spread over its two repositories


if __name__ == '__main__':
    unittest.main()
