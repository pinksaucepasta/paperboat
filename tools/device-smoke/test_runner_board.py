"""The controller's runner board (`~/bin/runner`, or PB_RUNNER_TEST): lease ends, dead hosts, and pools-keep.sh (mocks only).

The board tool lives on the controller, not in this repository: without it its tests are skipped.
"""
import fcntl
import os
import pathlib
import subprocess
import tempfile
import time
import unittest

HERE = pathlib.Path(__file__).resolve().parent
RUNNER = pathlib.Path(os.environ.get('PB_RUNNER_TEST', os.path.expanduser('~/bin/runner')))
SSH = '#!/bin/bash\ncat "$STUB_UP"\n'
# systemctl/systemd-run stubs: calls are logged; `show` answers STUB_STATE.
SYSTEMCTL = '#!/bin/bash\necho "systemctl $*" >> "$STUB_LOG"\ncase " $* " in *" show "*) echo "${STUB_STATE:-inactive}" ;; esac\n'
SYSTEMD_RUN = '#!/bin/bash\nprintf "systemd-run" >> "$STUB_LOG"; printf " [%s]" "$@" >> "$STUB_LOG"; echo >> "$STUB_LOG"\n'


class Base(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = pathlib.Path(tmp.name)
        self.home, self.bin, self.locks = self.root / 'home', self.root / 'bin', self.root / 'locks'
        for path in (self.home / '.ssh' / 'linuxpool-claims', self.bin, self.locks):
            path.mkdir(parents=True)
        self.claims = self.home / '.ssh' / 'linuxpool-claims'
        for name, body in (('ssh', SSH), ('systemctl', SYSTEMCTL), ('systemd-run', SYSTEMD_RUN)):
            (self.bin / name).write_text(body)
            (self.bin / name).chmod(0o755)
        self.up_file, self.log = self.root / 'up', self.root / 'calls'
        self.log.touch()
        self.up()

    def up(self, *slots):
        self.up_file.write_text(''.join(f'127.0.0.1:{22400 + n} \n' for n in slots))

    def env(self, **extra):
        return {**os.environ, 'HOME': str(self.home), 'PATH': f'{self.bin}:{os.environ["PATH"]}', 'STUB_UP': str(self.up_file),
                'STUB_LOG': str(self.log), 'RUNNER_LOCKS': str(self.locks), 'RUNNER_FLOCK': str(self.root / 'flock'), 'RUNNER_UP_TTL': '0',
                'T3CODE_THREAD_ID': 'me', 'OPENCODE_SESSION_ID': '', 'CLAUDE_CODE_SESSION_ID': '', 'PB_BOARD_HELD': '', 'POOL_KEEP_LOG': str(self.root / 'keep.log'),
                'WINPOOL_JUMP': 'jump', **extra}

    def lock(self, name, why, minutes=30, session='me'):
        path = self.locks / name
        path.mkdir()
        (path / 'owner').write_text(why + '\n')
        (path / 'exp').write_text(f'{int(time.time()) + minutes * 60}\n')
        (path / 'session').write_text(session + '\n')

    def end(self, slot, minutes):
        (self.claims / f'{slot}.end').write_text(f'{int(time.time() + minutes * 60 + 30)}\n')

    def note(self, slot, age_min, hours):
        (self.claims / f'{slot}.lease').write_text(f'{int(time.time() - age_min * 60)} {hours}\n')


@unittest.skipUnless(RUNNER.exists(), f'no {RUNNER}')
class BoardTest(Base):
    def runner(self, *args, **extra):
        return subprocess.run(['bash', str(RUNNER), *args], env=self.env(**extra), capture_output=True, text=True, timeout=60)

    def line(self, name):
        done = self.runner('board')
        self.assertEqual(done.returncode, 0, done.stderr)
        return next(line for line in done.stdout.splitlines() if line.startswith(name + ' '))

    def ist(self, epoch):
        return time.strftime('%H:%M', time.gmtime(epoch + 19800))

    def test_board_shows_when_each_host_ends(self):
        self.up(1, 2, 3, 4)
        self.end(1, 100)
        self.note(2, 60, 3)  # 120 min left by the dispatch note
        self.end(3, 40)
        self.lock('linuxpool-3', 'lane: long')
        end = int((self.claims / '1.end').read_text())
        self.assertEqual(self.line('linuxpool-1'), f'linuxpool-1 up FREE | lease ends {self.ist(end)} IST (100m left)')
        self.assertRegex(self.line('linuxpool-2'), r'FREE \| lease ends \d\d:\d\d IST \((119|120)m left\)$')
        self.assertRegex(self.line('linuxpool-3'), r'up held \d+m lane: long +\| lease ends .*\(40m left\) ENDING: move')
        self.assertTrue(self.line('linuxpool-4').endswith('FREE | lease end unknown'))

    def test_a_newer_dispatch_note_replaces_the_reading_of_the_old_runner(self):
        self.up(1)
        self.end(1, 10)
        os.utime(self.claims / '1.end', (time.time() - 600,) * 2)
        self.note(1, 0, 5)
        self.assertRegex(self.line('linuxpool-1'), r'\((299|300)m left\)')

    def test_take_min_refuses_a_host_that_ends_too_soon_or_unknown(self):
        self.up(1, 2, 3)
        self.end(1, 49)
        self.end(3, 80)
        done = self.runner('take', '--min', '30', 'linuxpool', '45', 'lane: run')
        self.assertEqual((done.returncode, done.stdout), (0, 'linuxpool-3\n'), done.stderr)
        done = self.runner('take', 'linuxpool', '45', 'lane: other', '--min', '30')
        self.assertEqual(done.returncode, 3)
        self.assertIn('without 50m of lease left', done.stderr)
        self.assertRegex(done.stderr, r'linuxpool-1 lease ends .*\(49m left\)')
        self.assertIn('linuxpool-2 lease end unknown', done.stderr)
        done = self.runner('take', 'linuxpool', '45', 'lane: other')  # no --min: the minutes asked for are the run
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stdout, 'linuxpool-2\n')  # lease end unknown is only refused with --min
        done = self.runner('take', 'linuxpool', '45', 'lane: third')
        self.assertEqual(done.returncode, 3, done.stdout)
        self.assertIn('without 65m of lease left', done.stderr)
        self.assertEqual(self.runner('take', 'linuxpool', '25', 'lane: short').stdout, 'linuxpool-1\n')
        self.assertEqual(self.runner('take', '--min', '600', 'hermes', '45', 'lane').stdout, 'hermes\n')  # no GitHub lease

    def test_renew_and_keep_warn_when_the_host_is_about_to_end(self):
        self.up(1, 2)
        self.end(1, 200)
        self.end(2, 25)
        self.lock('linuxpool-1', 'lane: long')
        self.lock('linuxpool-2', 'lane: ending')
        for args, warned in ((('renew', 'linuxpool-1', '60'), False), (('keep', 'linuxpool-1'), False),
                             (('renew', 'linuxpool-2', '10'), True), (('keep', 'linuxpool-2'), True)):
            with self.subTest(args=args):
                done = self.runner(*args)
                self.assertEqual(done.returncode, 0, done.stderr)
                self.assertEqual('WARNING: linuxpool-2 ends' in done.stderr, warned, done.stderr)

    def test_a_run_that_outlasts_the_host_is_refused_by_guard(self):
        self.up(1)
        self.end(1, 70)
        for lock in (False, True):  # a free host, then the caller's own
            if lock:
                self.lock('linuxpool-1', 'lane: mine')
            done = self.runner('guard', 'linuxpool-1', 'p', '1', PB_RUN_MIN='60')
            self.assertEqual((done.returncode, done.stdout), (3, ''), done.stderr)
            self.assertIn('too short for a 60 min run', done.stderr)
            self.assertEqual((self.locks / 'linuxpool-1').exists(), lock)  # a refusal leaves no lock behind
        self.assertEqual(self.runner('guard', 'linuxpool-1', 'p', '1', PB_RUN_MIN='45').stdout, 'mine\n')
        self.assertEqual(self.runner('guard', 'linuxpool-1', 'p', '1', PB_RUN_MIN='').stdout, 'mine\n')
        self.assertEqual(self.runner('guard', 'hermes', 'p', '1', PB_RUN_MIN='600').returncode, 0)  # no GitHub lease

    def test_a_test_helper_that_names_no_duration_gets_its_job_types_default(self):
        self.up(1)
        self.end(1, 40)
        self.lock('linuxpool-1', 'lane: mine')
        for purpose, code in (('remote-test: wt cli abc', 3), ('remote-test: wt prepush abc', 0), ('win-remote-test: wt cli abc', 3),
                              ('nightly: wt abc', 3), ('lane: by hand', 0)):
            with self.subTest(purpose=purpose):
                done = self.runner('guard', 'linuxpool-1', purpose, '1', PB_RUN_MIN='')
                self.assertEqual(done.returncode, code, done.stderr)

    def test_board_says_that_a_static_host_has_no_lease_end(self):
        self.assertTrue(self.line('hermes').endswith('FREE | no lease end'), self.line('hermes'))

    def test_expiring_lists_hosts_ending_soon_with_their_holder(self):
        self.up(1, 2, 3)
        self.end(1, 20)
        self.end(2, 25)
        self.end(3, 40)
        self.lock('linuxpool-2', 'lane: x')
        lines = self.runner('expiring').stdout.splitlines()
        self.assertEqual(len(lines), 2, lines)
        self.assertRegex(lines[0], r'^linuxpool-1 lease ends \d\d:\d\d IST \(20m left\) FREE$')
        self.assertRegex(lines[1], r'^linuxpool-2 lease .*\(25m left\) held by lane: x')
        self.assertEqual(len(self.runner('expiring', '60').stdout.splitlines()), 3)

    def test_a_dead_host_voids_its_lock_and_the_lane_fails_clearly(self):
        for why in ('keep saw no job', 'the job end passed'):
            with self.subTest(why=why):
                slot = 1 if why == 'keep saw no job' else 2
                name = f'linuxpool-{slot}'
                self.lock(name, 'lane: dead one')
                if slot == 1:
                    (self.claims / '1.dead').write_text(f'{int(time.time())}\n')
                else:
                    self.end(2, -5)
                self.assertRegex(self.line(name), f'^{name} down DEAD .*was: lane: dead one')
                for args in (('renew', name, '30'), ('keep', name), ('guard', name, 'p', '1')):
                    done = self.runner(*args)
                    self.assertNotEqual(done.returncode, 0, args)
                    self.assertIn(f'{name} is DEAD', done.stderr, args)
                # the slot gets a new runner: the old lane is still told, anyone else may use it
                self.up(slot)
                self.note(slot, 0, 5)
                self.assertRegex(self.line(name), f'^{name} up FREE')
                self.assertEqual(self.runner('renew', name, '30').returncode, 4)
                self.assertEqual(self.runner('guard', name, 'p', '1').returncode, 3)
                done = self.runner('guard', name, 'p', '1', T3CODE_THREAD_ID='someone-else')
                self.assertEqual(done.stdout, 'taken\n', done.stderr)
                self.up()

    def test_a_tunnel_drop_is_not_dead(self):
        self.lock('linuxpool-1', 'lane: x')
        self.end(1, 100)
        (self.claims / '1.dead').write_text('')  # keep emptied it: the job runs
        self.assertRegex(self.line('linuxpool-1'), '^linuxpool-1 down held ')
        self.assertEqual(self.runner('renew', 'linuxpool-1', '30').stdout, 'ok\n')

    def test_board_header_shows_the_main_owner_usage(self):
        self.assertEqual(self.runner('board').stdout.splitlines()[3], '# main owner usage unknown: no keep has counted it yet')
        (self.home / '.ssh' / 'main-owner.usage').write_text('main owner 18/20 jobs, 1/5 macOS (as of 22:05 IST)\n')
        self.assertEqual(self.runner('board').stdout.splitlines()[3], '# main owner 18/20 jobs, 1/5 macOS (as of 22:05 IST)')

    def test_board_header_has_each_keep_target_and_queue(self):
        (self.claims / 'keep.target').write_text('60 5\n')
        (self.claims / 'keep.pid').write_text(f'{os.getpid()}\n')
        (self.claims / 'keep.status').write_text('21:00 IST target=60 want=60 fresh=40 queued: default=2(oldest 90m)\n')
        out = self.runner('board').stdout.splitlines()
        self.assertEqual(out[0], f'# linuxpool keep: pid {os.getpid()} target 60 | last round 21:00 IST target=60 want=60 '
                                 'fresh=40 queued: default=2(oldest 90m)')
        self.assertEqual(out[1:3], ['# macpool keep: NOT RUNNING', '# winpool keep: NOT RUNNING'])


# A jump host that takes 2 s to answer and counts its probes; STUB_UP.fail makes it unreachable.
SLOW_SSH = '#!/bin/bash\necho probe >> "$STUB_LOG.probes"\nsleep "${STUB_SSH_SECONDS:-2}"\n[ ! -e "$STUB_UP.fail" ] || exit 255\ncat "$STUB_UP"\n'


@unittest.skipUnless(RUNNER.exists(), f'no {RUNNER}')
class ConcurrencyTest(Base):
    def setUp(self):
        super().setUp()
        (self.bin / 'ssh').write_text(SLOW_SSH)

    def start(self, *args, **extra):
        return subprocess.Popen(['bash', str(RUNNER), *args], env=self.env(**{'RUNNER_UP_TTL': '60', **extra}),
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)

    def finish(self, proc):
        out, err = proc.communicate(timeout=90)
        return proc.returncode, out, err

    def probes(self):
        path = pathlib.Path(str(self.log) + '.probes')
        return len(path.read_text().splitlines()) if path.exists() else 0

    def test_forty_calls_at_once_share_one_probe_and_never_share_a_host(self):
        self.up(*range(1, 21))
        for slot in range(31, 36):
            self.lock(f'linuxpool-{slot}', 'lane: older')
        calls = ([('take', 'linuxpool', '30', f'lane: {n}') for n in range(20)] + [('board',)] * 10 +
                 [('renew', f'linuxpool-{slot}', '45') for slot in range(31, 36)] +
                 [('free', f'linuxpool-{slot}') for slot in range(41, 43)] +
                 [('guard', 'pbvm2', 'p', '1'), ('guard', 'pbvm3', 'p', '1'), ('expiring',)])
        self.assertEqual(len(calls), 40)
        begun = time.time()
        results = [self.finish(p) for p in [self.start(*call) for call in calls]]
        took = time.time() - begun
        for call, (code, out, err) in zip(calls, results):
            self.assertEqual(code, 0, (call, out, err))
        taken = [out.strip() for call, (_, out, _) in zip(calls, results) if call[0] == 'take']
        self.assertEqual(sorted(taken), sorted(f'linuxpool-{n}' for n in range(1, 21)))
        for slot in taken:
            self.assertTrue((self.locks / slot / 'owner').read_text().startswith('lane: '))
        for call, (_, out, _) in zip(calls, results):
            if call[0] == 'board':
                self.assertIn('\nlinuxpool-31 down held ', out)
        self.assertEqual(self.probes(), 1)
        self.assertLess(took, 40, f'{took:.0f}s: the calls queued behind each other')

    def test_a_probe_runs_without_the_board_lock(self):
        self.lock('linuxpool-7', 'lane: x')
        slow = self.start('board', STUB_SSH_SECONDS='8')
        self.addCleanup(slow.kill)
        time.sleep(1)
        begun = time.time()
        self.assertEqual(self.finish(self.start('free', 'linuxpool-7', RUNNER_LOCK_WAIT='3'))[0], 0)
        self.assertLess(time.time() - begun, 3)
        self.assertEqual(self.finish(slow)[0], 0)

    def test_reads_share_the_lock_and_a_wait_too_long_says_so(self):
        self.up(1)
        with open(self.root / 'flock', 'a') as held:
            fcntl.flock(held, fcntl.LOCK_SH)  # another reader
            code, out, err = self.finish(self.start('board', RUNNER_LOCK_WAIT='1', STUB_SSH_SECONDS='0'))
            self.assertEqual(code, 0, err)
            fcntl.flock(held, fcntl.LOCK_EX)  # a writer that does not let go
            for args in (('board',), ('take', 'linuxpool', '30', 'lane')):
                code, out, err = self.finish(self.start(*args, RUNNER_LOCK_WAIT='1'))
                self.assertEqual((code, out), (5, ''), args)
                self.assertIn('gave up after 1 s waiting for the board lock', err)
        self.assertFalse((self.locks / 'linuxpool-1').exists())

    def test_an_unreachable_jump_host_is_an_error_not_an_empty_pool(self):
        self.lock('linuxpool-1', 'lane: x')
        (self.claims / '1.dead').write_text(f'{int(time.time())}\n')
        pathlib.Path(str(self.up_file) + '.fail').touch()
        for args in (('board',), ('take', 'linuxpool', '30', 'lane'), ('renew', 'linuxpool-1', '30'), ('keep', 'linuxpool-1'),
                     ('guard', 'linuxpool-1', 'p', '1'), ('expiring',)):
            with self.subTest(args=args):
                code, out, err = self.finish(self.start(*args, STUB_SSH_SECONDS='0'))
                self.assertEqual((code, out), (6, ''), err)
                self.assertIn('cannot list the hosts', err)
        self.assertFalse((self.locks / 'linuxpool-1' / 'dead').exists())


# ssh stub for listed hosts: the jump host lists STUB_UP; another host answers if its alias is a line of STUB_ALIVE (a dead
# one after 2 s, as a timeout would). Every alias asked is recorded.
HOSTS_SSH = """#!/bin/bash
case "$*" in *"ss -ltnH"*) cat "$STUB_UP"; exit 0 ;; esac
while [ $# -gt 0 ] && [ "$1" != -- ]; do shift; done
echo "$2" >> "$STUB_LOG.asked"
grep -qxF -- "$2" "$STUB_ALIVE" && exit 0
sleep 2; exit 255
"""


@unittest.skipUnless(RUNNER.exists(), f'no {RUNNER}')
class StaticHostsTest(Base):
    def setUp(self):
        super().setUp()
        (self.bin / 'ssh').write_text(HOSTS_SSH)
        self.hosts, self.alive = self.root / 'static-hosts.tsv', self.root / 'alive'
        self.listing('# name alias platform\n\naz-1\tazure-one\tlinux\naz-2 ops@azure-two linux\naz-3 azure-three linux\n'
                     'pbvm1 pbvm1 linux')  # no newline at the end
        self.answering('azure-one', 'ops@azure-two', 'pbvm1')

    def listing(self, text):
        self.hosts.write_text(text)

    def answering(self, *aliases):
        self.alive.write_text(''.join(a + '\n' for a in aliases))

    def runner(self, *args, **extra):
        return subprocess.run(['bash', str(RUNNER), *args], capture_output=True, text=True, timeout=60,
                              env=self.env(RUNNER_STATIC_HOSTS=str(self.hosts), STUB_ALIVE=str(self.alive), **extra))

    def board(self):
        done = self.runner('board')
        self.assertEqual(done.returncode, 0, done.stderr)
        return {line.split()[0]: line for line in done.stdout.splitlines() if not line.startswith('#')}

    def test_listed_hosts_show_up_or_down_with_no_lease(self):
        board = self.board()
        for name in ('az-1', 'az-2', 'pbvm1'):
            self.assertEqual(board[name], f'{name} up FREE | no lease end')
        self.assertEqual(board['az-3'], 'az-3 down FREE')
        self.assertEqual(board['hermes'], 'hermes up FREE | no lease end')
        self.assertEqual(self.runner('expiring', '600').stdout, '')

    def test_take_free_and_min_work_by_name_and_family(self):
        taken = [self.runner('take', '--min', '600', 'az', '30', f'lane {n}') for n in range(3)]
        self.assertEqual([t.stdout for t in taken[:2]], ['az-1\n', 'az-2\n'], taken[0].stderr)
        self.assertEqual(taken[2].returncode, 3)  # az-3 is down: never handed out
        self.assertEqual(self.runner('free', 'az-2').stdout, 'az-2 free\n')
        self.assertEqual(self.runner('take', 'az-2', '30', 'lane x').stdout, 'az-2\n')
        self.assertEqual(self.runner('renew', 'az-1', '45').stdout, 'ok\n')
        self.assertEqual(self.runner('take', 'pbvm1', '30', 'lane y').stdout, 'pbvm1\n')

    def test_guard_knows_a_listed_host_by_name_and_alias(self):
        for spelling in ('azure-two', 'ops@azure-two'):
            with self.subTest(spelling=spelling):
                self.assertEqual(self.runner('guard', spelling, 'run', '1').stdout, 'taken\n')
                self.assertTrue((self.locks / 'az-2' / 'owner').exists())
                other = self.runner('guard', 'az-2', 'run', '2', T3CODE_THREAD_ID='someone-else')
                self.assertEqual(other.returncode, 3)
                self.assertIn('az-2 is held by another lane', other.stderr)
                self.assertEqual(self.runner('keep', spelling).returncode, 0)
                self.assertEqual(self.runner('unguard', spelling, '1').returncode, 0)
                self.assertFalse((self.locks / 'az-2').exists())
        self.assertEqual(self.runner('guard', 'unlisted-host', 'run', '1').stdout, 'none\n')

    def test_bad_lines_are_skipped_and_never_become_paths_or_ssh_options(self):
        self.listing('../escape azure-one linux\naz-9 -oProxyCommand=boom linux\nlinuxpool-7 azure-one linux\n'
                     'az-8\nAZ azure-one linux\n$(touch${IFS}pwned) azure-one linux\naz-1 azure-one linux\n')
        done = self.runner('board')
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertEqual(done.stderr.count('is skipped'), 6, done.stderr)
        self.assertEqual(pathlib.Path(str(self.log) + '.asked').read_text().split(), ['azure-one'])
        names = [line.split()[0] for line in done.stdout.splitlines() if not line.startswith('#')]
        self.assertEqual(names, ['apple', 'az-1', 'hermes', 'pbvm2', 'pbvm3'])
        self.assertEqual(self.runner('take', 'linuxpool', '30', 'lane').returncode, 3)
        self.assertEqual(self.runner('guard', '../escape', 'run', '1').stdout, 'none\n')
        self.assertFalse((self.root / 'escape').exists())
        self.assertFalse(pathlib.Path('pwned').exists())

    def test_twelve_hosts_are_asked_at_once(self):
        self.listing(''.join(f'az-{n} dead-{n} linux\n' for n in range(1, 13)))
        begun = time.time()
        self.assertEqual(self.board()['az-12'], 'az-12 down FREE')
        self.assertLess(time.time() - begun, 10, 'one after another would take 24 s')


class SupervisorTest(Base):
    def supervisor(self, *args, **extra):
        return subprocess.run(['bash', str(HERE / 'pools-keep.sh'), *args], env=self.env(**extra), capture_output=True,
                              text=True, timeout=60)

    def test_start_runs_keep_in_a_unit_that_restarts_it_and_passes_no_tokens(self):
        done = self.supervisor('start', 'linuxpool', '12', '4', GH_TOKEN='sekrit', POOL_KEEP_IDLE='900')
        self.assertEqual(done.returncode, 0, done.stderr)
        call = next(line for line in self.log.read_text().splitlines() if line.startswith('systemd-run'))
        for part in ('[--unit=pb-keep-linuxpool]', '[--property=Restart=on-failure]', '[--setenv=POOL_KEEP_IDLE=900]',
                     f'[{HERE}/pools-keep.sh] [run] [linuxpool]', 'pools-keep.sh exited linuxpool'):
            self.assertIn(part, call)
        self.assertNotIn('sekrit', call)
        self.assertEqual((self.claims / 'keep.target').read_text(), '12 4\n')

    def test_an_unsupervised_keep_is_named_and_no_second_one_is_started(self):
        (self.claims / 'keep.pid').write_text('4242\n')
        with open(self.claims / 'keep.lock', 'w') as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            done = self.supervisor('start', 'linuxpool', '12')
        self.assertNotEqual(done.returncode, 0)
        self.assertIn('unsupervised linuxpool keep runs as pid 4242', done.stderr)
        self.assertNotIn('systemd-run', self.log.read_text())

    def test_why_the_unit_ended_is_logged(self):
        self.supervisor('exited', 'macpool', SERVICE_RESULT='signal', EXIT_CODE='killed', EXIT_STATUS='KILL')
        self.assertIn('macpool supervisor: keep ended: result=signal code=killed status=KILL: systemd restarts it',
                      (self.root / 'keep.log').read_text())

    def test_bad_arguments_are_refused(self):
        for args in (('start', 'linuxpool'), ('start', 'nopool', '3'), ('start', 'linuxpool', '3', '9'), ('stop', 'x')):
            with self.subTest(args=args):
                self.assertNotEqual(self.supervisor(*args).returncode, 0)
        self.assertNotIn('systemd-run', self.log.read_text())


@unittest.skipUnless(RUNNER.exists(), f'no {RUNNER}')
class FreeOwnershipTest(Base):
    def runner(self, *args, new_session=False, **extra):
        return subprocess.run(['bash', str(RUNNER), *args], env=self.env(**extra), capture_output=True, text=True,
                              timeout=60, start_new_session=new_session)

    def setUp(self):
        super().setUp()
        self.up(1, 2)

    def take(self, why='lane a: suite', **extra):
        done = self.runner('take', 'linuxpool-1', '30', why, **extra)
        self.assertEqual(done.returncode, 0, done.stderr)

    def held(self):
        return (self.locks / 'linuxpool-1').is_dir()

    def forced(self):
        log = self.root / 'runner-force.log'
        return log.read_text().splitlines() if log.exists() else []

    def test_only_the_session_that_holds_a_lock_frees_it(self):
        self.take()
        for extra in ({'T3CODE_THREAD_ID': 'other'}, {'T3CODE_THREAD_ID': 'other', 'PB_BOARD_HELD': '1'},
                      {'T3CODE_THREAD_ID': ''}):
            with self.subTest(extra=extra):
                done = self.runner('free', 'linuxpool-1', **extra)
                self.assertEqual(done.returncode, 3, done.stdout)
                self.assertIn('not freed: another session holds it', done.stderr)
                self.assertIn('lane a: suite', done.stderr)
                self.assertNotIn('--force', done.stderr)  # no recipe for getting past the refusal
                self.assertTrue(self.held())
        done = self.runner('free', 'linuxpool-1')
        self.assertEqual((done.returncode, done.stdout), (0, 'linuxpool-1 free\n'), done.stderr)
        self.assertFalse(self.held())
        self.assertEqual(self.forced(), [])

    def test_agent_sessions_without_a_thread_id_are_told_apart(self):
        spark = {'T3CODE_THREAD_ID': '', 'OPENCODE_SESSION_ID': 'ses_a'}
        self.take(**spark)
        for other in ({'T3CODE_THREAD_ID': '', 'OPENCODE_SESSION_ID': 'ses_b'}, {'T3CODE_THREAD_ID': ''},
                      {'T3CODE_THREAD_ID': 'ses_a'}):
            self.assertEqual(self.runner('free', 'linuxpool-1', **other).returncode, 3, other)
        self.assertEqual(self.runner('free', 'linuxpool-1', **spark).returncode, 0)

    def test_with_no_agent_session_the_process_session_holds_the_lock(self):
        none = {'T3CODE_THREAD_ID': ''}
        self.take(**none)
        self.assertEqual(self.runner('free', 'linuxpool-1', new_session=True, **none).returncode, 3)
        self.assertEqual(self.runner('free', 'linuxpool-1', **none).returncode, 0)

    def test_a_lock_without_a_recorded_session_needs_force(self):
        self.lock('linuxpool-1', 'old lane', session='')
        self.assertEqual(self.runner('free', 'linuxpool-1').returncode, 3)
        self.assertTrue(self.held())

    def test_force_needs_the_exact_holder_text_and_is_logged(self):
        self.take('lane a: suite 2faa')
        other = {'T3CODE_THREAD_ID': 'other'}
        for args, code in ((('--force',), 2), (('--holder', 'lane a: suite 2faa'), 2), (('--force', '--holder'), 2),
                           (('--force', '--holder', 'lane a: suite'), 3), (('--force', '--holder', ''), 3),
                           (('--force', '--holder', 'LANE A: SUITE 2FAA'), 3), (('--yes',), 2)):
            with self.subTest(args=args):
                self.assertEqual(self.runner('free', 'linuxpool-1', *args, **other).returncode, code)
                self.assertTrue(self.held())
        self.assertEqual(self.forced(), [])
        done = self.runner('free', 'linuxpool-1', '--force', '--holder', 'lane a: suite 2faa', **other)
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertFalse(self.held())
        self.assertEqual(len(self.forced()), 1)
        self.assertRegex(self.forced()[0], r'^\S+Z forced free of linuxpool-1 by session other; it was held by session me: lane a: suite 2faa$')

    def test_an_expired_or_missing_lock_frees_as_before(self):
        other = {'T3CODE_THREAD_ID': 'other'}
        self.lock('linuxpool-1', 'lane gone', minutes=-1)
        self.assertEqual(self.runner('free', 'linuxpool-1', **other).returncode, 0)
        self.assertFalse(self.held())
        self.assertEqual(self.runner('free', 'linuxpool-1', **other).returncode, 0)
        self.assertEqual(self.forced(), [])

    def test_a_test_runs_own_guard_lock_is_still_released(self):
        spark = {'T3CODE_THREAD_ID': '', 'OPENCODE_SESSION_ID': 'ses_a'}
        self.assertEqual(self.runner('guard', 'linuxpool-1', 'remote-test: x', str(os.getpid()), **spark).stdout, 'taken\n')
        self.assertEqual(self.runner('guard', 'linuxpool-1', 'remote-test: y', str(os.getpid()), **spark).stdout, 'mine\n')
        self.runner('unguard', 'linuxpool-1', str(os.getpid()), T3CODE_THREAD_ID='', OPENCODE_SESSION_ID='ses_b')
        self.assertTrue(self.held())
        self.runner('unguard', 'linuxpool-1', str(os.getpid()), **spark)
        self.assertFalse(self.held())


# macpool.sh as the board calls it: logs the call; `ondemand` names $STUB_ONDEMAND, or fails without it.
MACPOOL = '''#!/bin/bash
echo "macpool $* owner=$MACPOOL_OWNER" >> "$STUB_LOG"
case $1 in
ondemand) [ -n "${STUB_ONDEMAND:-}" ] || exit 1; echo "$STUB_ONDEMAND" ;;
destroy) [ -z "${STUB_DESTROY_FAILS:-}" ] ;;
esac
'''


@unittest.skipUnless(RUNNER.exists(), f'no {RUNNER}')
class BlacksmithTest(Base):
    def setUp(self):
        super().setUp()
        self.mac = self.home / '.ssh' / 'macpool-claims'
        self.mac.mkdir()
        (self.root / 'pool').mkdir()
        for pool in ('linuxpool', 'macpool', 'winpool'):
            (self.root / 'pool' / f'{pool}.sh').write_text(MACPOOL.replace('"macpool $*', f'"{pool} $*'))
        self.win = self.home / '.ssh' / 'winpool-claims'
        self.win.mkdir()
        self.up_file.write_text(''.join(f'127.0.0.1:{22300 + n} \n' for n in (2, 7)))

    def runner(self, *args, **extra):
        return subprocess.run(['bash', str(RUNNER), *args], capture_output=True, text=True, timeout=60,
                              env=self.env(RUNNER_POOL_DIR=str(self.root / 'pool'), STUB_ONDEMAND=extra.pop('mac', 'macpool-2'),
                                           **extra))

    def calls(self):
        return [line for line in self.log.read_text().splitlines() if line.startswith(('linuxpool ', 'macpool ', 'winpool '))]

    def mark(self, slot):
        (self.mac / f'{slot}.ondemand').write_text(f'{int(time.time()) + 3600}\n')

    def test_take_blacksmith_requests_one_and_locks_it(self):
        done = self.runner('take', '--blacksmith', 'macos', 'golden: G-25 mac')
        self.assertEqual((done.returncode, done.stdout), (0, 'macpool-2\n'), done.stderr)
        self.assertEqual(self.calls(), ['macpool ondemand 2 owner=/home/ubuntu/paperboat'])
        self.assertEqual((self.locks / 'macpool-2' / 'owner').read_text().strip(), 'golden: G-25 mac')
        self.assertEqual((self.locks / 'macpool-2' / 'session').read_text().strip(), 'me')
        self.assertRegex(self.runner('board').stdout, r'(?m)^macpool-2 up held (59|60)m golden: G-25 mac')

    def test_a_new_blacksmith_runner_shows_up_at_once_despite_the_shared_probe(self):
        self.up_file.write_text(f'127.0.0.1:{22300 + 7} \n')
        self.assertEqual(self.runner('board', RUNNER_UP_TTL='600').returncode, 0)  # probed before it existed
        self.up_file.write_text(''.join(f'127.0.0.1:{22300 + n} \n' for n in (2, 7)))
        self.assertEqual(self.runner('take', '--blacksmith', 'macos', 'lane', RUNNER_UP_TTL='600').returncode, 0)
        self.assertRegex(self.runner('board', RUNNER_UP_TTL='600').stdout, r'(?m)^macpool-2 up held')

    def test_take_blacksmith_sizes_the_lease_from_min_and_never_past_three_hours(self):
        for minutes, hours in (('30', '2'), ('100', '3')):
            with self.subTest(minutes=minutes):
                self.log.write_text('')
                self.runner('take', '--min', minutes, '--blacksmith', 'macos', 'lane')
                self.assertEqual(self.calls(), [f'macpool ondemand {hours} owner=/home/ubuntu/paperboat'])
        self.log.write_text('')
        for args in (('take', '--min', '200', '--blacksmith', 'windows', 'lane'), ('take', '--blacksmith', 'bsd', 'lane'),
                     ('take', '--blacksmith', 'macos')):
            self.assertEqual(self.runner(*args).returncode, 2, args)
        self.assertEqual(self.calls(), [])

    def test_a_failed_request_holds_nothing(self):
        done = self.runner('take', '--blacksmith', 'macos', 'lane', mac='')
        self.assertEqual(done.returncode, 3)
        self.assertFalse(list(self.locks.iterdir()))

    def test_take_macpool_never_hands_out_an_on_demand_mac(self):
        self.mark(2)  # asked for and not locked yet
        done = self.runner('take', 'macpool', '30', 'other lane')
        self.assertEqual(done.stdout, 'macpool-7\n', done.stderr)
        self.assertEqual(self.runner('take', 'macpool-2', '30', 'other lane').returncode, 3)
        (self.mac / '2.ondemand').write_text('')  # destroyed: the slot is a slot again
        self.assertEqual(self.runner('take', 'macpool-2', '30', 'other lane').returncode, 0)

    def test_free_destroys_the_blacksmith_vm_and_says_when_it_could_not(self):
        self.runner('take', '--blacksmith', 'macos', 'lane')
        self.log.write_text('')
        done = self.runner('free', 'macpool-2')
        self.assertEqual((done.returncode, done.stdout), (0, 'macpool-2 free\n'), done.stderr)
        self.assertEqual(self.calls(), ['macpool destroy 2 owner=/home/ubuntu/paperboat'])
        done = self.runner('free', 'macpool-2', STUB_DESTROY_FAILS='1')
        self.assertEqual(done.returncode, 7)
        self.assertIn('may still run', done.stderr)

    def test_free_of_another_lanes_blacksmith_mac_is_refused(self):
        self.runner('take', '--blacksmith', 'macos', 'lane a')
        self.log.write_text('')
        done = self.runner('free', 'macpool-2', T3CODE_THREAD_ID='someone else')
        self.assertEqual(done.returncode, 3)
        self.assertEqual(self.calls(), [])
        self.assertTrue((self.locks / 'macpool-2').is_dir())
        self.assertEqual(self.runner('free', 'macpool-2', '--force', '--holder', 'lane a',
                                     T3CODE_THREAD_ID='someone else').returncode, 0)
        self.assertEqual(self.calls(), ['macpool destroy 2 owner=/home/ubuntu/paperboat'])

    def test_windows_on_demand_is_taken_kept_from_others_and_destroyed(self):
        self.up_file.write_text(''.join(f'127.0.0.1:{22200 + n} \n' for n in (6, 13)))
        done = self.runner('take', '--blacksmith', 'windows', 'golden: G-25 windows', mac='winpool-13')
        self.assertEqual((done.returncode, done.stdout), (0, 'winpool-13\n'), done.stderr)
        self.assertEqual(self.calls(), ['winpool ondemand 2 owner=/home/ubuntu/paperboat'])
        (self.win / '13.ondemand').write_text(f'{int(time.time()) + 7200}\n')
        self.assertEqual(self.runner('take', 'winpool', '30', 'other').stdout, 'winpool-6\n')
        self.assertEqual(self.runner('free', 'winpool-13', T3CODE_THREAD_ID='someone else').returncode, 3)
        self.log.write_text('')
        self.assertEqual(self.runner('free', 'winpool-13').returncode, 0)
        self.assertEqual(len(self.calls()), 1)
        self.assertTrue(self.calls()[0].startswith('winpool destroy 13 '), self.calls())

    def test_linux_on_demand_is_taken_kept_from_others_and_destroyed(self):
        self.linux = self.home / '.ssh' / 'linuxpool-claims'
        self.up(3, 25)
        done = self.runner('take', '--blacksmith', 'linux', 'golden: G-13 linux', mac='linuxpool-3')
        self.assertEqual((done.returncode, done.stdout), (0, 'linuxpool-3\n'), done.stderr)
        self.assertEqual(self.calls(), ['linuxpool ondemand 2 owner=/home/ubuntu/paperboat'])
        (self.linux / '3.ondemand').write_text(f'{int(time.time()) + 7200}\n')
        self.assertEqual(self.runner('take', 'linuxpool', '30', 'other').stdout, 'linuxpool-25\n')
        self.log.write_text('')
        self.assertEqual(self.runner('free', 'linuxpool-3').returncode, 0)
        self.assertTrue(self.calls() and self.calls()[0].startswith('linuxpool destroy 3 '), self.calls())

    def test_free_of_other_hosts_asks_nothing(self):
        for name in ('macpool-7', 'linuxpool-2', 'macpool-12', 'winpool-6'):
            self.assertEqual(self.runner('free', name).returncode, 0)
        self.assertEqual(self.calls(), [])


if __name__ == '__main__':
    unittest.main()
