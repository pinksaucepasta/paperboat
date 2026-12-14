"""Own build hosts (E2E_BUILD_HOST): locked, used for building alone, freed however the build ends, a pool runner when
none will do; and the golden guard goes on refusing them. A fake runner tool; no ssh, no runners."""
import os
from pathlib import Path
import re
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core import platforms as P, verdict as V
from e2e.fixtures import build, devices, pool
from e2e.platforms import guard
from e2e.platforms.base import Result
from e2e.platforms.linux import LinuxDevice
from e2e.platforms.ssh import SshHost

E2E = Path(__file__).resolve().parents[1]
COMMIT = 'abc123def4567890abc123def4567890abc12345'
PURPOSE = 'e2e golden build abc123def456'
GO = f'go{build.wanted_go()}'
ROOMY = f'go version {GO} linux/amd64\n/dev/sda1 200000000 100000000 90000000 53% /\n'


class Runner:
    """take and free against a directory of locks, like the real tool's."""

    def __init__(self, case, held=(), free_code=0):
        directory = tempfile.TemporaryDirectory()
        case.addCleanup(directory.cleanup)
        self.locks, self.held, self.free_code, self.calls = Path(directory.name), set(held), free_code, []
        for patcher in (mock.patch.object(pool, 'run_tool', self.run), mock.patch.object(pool, 'LOCKS', self.locks)):
            patcher.start()
            case.addCleanup(patcher.stop)

    def run(self, command, *arguments, **_):
        self.calls.append((command, *arguments))
        done = subprocess.CompletedProcess([command], 0, '', '')
        if command == 'take':
            name, _minutes, purpose = arguments
            if name in self.held:
                done.returncode = 3
                return done
            (self.locks / name).mkdir()
            (self.locks / name / 'owner').write_text(purpose + '\n')
            done.stdout = name + '\n'
        elif command == 'free':
            done.returncode = self.free_code
            if not done.returncode:
                (self.locks / arguments[0] / 'owner').unlink()
        return done

    def locked(self):
        return sorted(path.parent.name for path in self.locks.glob('*/owner'))


class Hosts(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        dsn = Path(directory.name) / 'dsn'
        dsn.write_text('not-a-real-dsn\n')
        self.answers, self.built, self.pooled, self.said = {}, [], [], []
        self.pool_claim = mock.Mock()
        self.build_on = lambda host, *a: self.built.append(host.alias) or 'manifest'

        def answer(host, command, timeout=60, input=None):
            found = self.answers.get(host.alias, (0, ROOMY))
            if isinstance(found, BaseException):
                raise found
            return Result(found[0], found[1], '', 0.0, command)

        def claim_prepared(name, *a, **k):
            self.pooled.append(name)
            claim = self.pool_claim
            claim.name = 'linuxpool-7'
            return claim, mock.Mock(alias='linuxpool-7')

        for patcher in (mock.patch.object(build, 'DSN_FILE', dsn), mock.patch.object(build, 'say', self.said.append),
                        mock.patch.object(build.config, 'api_url', return_value='https://api.example.test'),
                        mock.patch.object(build.BuildHost, 'run', answer),
                        mock.patch.object(build, 'build_on', lambda *a: self.build_on(*a)),
                        mock.patch.object(pool, 'claim_prepared', claim_prepared)):
            patcher.start()
            self.addCleanup(patcher.stop)

    def run_build(self, setting='pbvm2,hermes', sabotage=''):
        with mock.patch.dict('os.environ', {'E2E_BUILD_HOST': setting}):
            return build.build(COMMIT, sabotage)

    def test_unset_is_a_pool_runner_and_locks_no_own_host(self):
        runner = Runner(self)
        self.assertEqual(self.run_build(''), 'manifest')
        self.assertEqual((self.pooled, self.built, runner.calls), (['linuxpool'], ['linuxpool-7'], []))

    def test_any_other_name_is_refused_before_anything_is_taken(self):
        runner = Runner(self)
        for setting in ('pbvm3', 'apple', 'oracle', 'anvit', 'linuxpool-1', 'pbvm2,pbvm3', 'root@pbvm2', 'PBVM2',
                        'pbvm2 hermes', '-oProxyCommand=x'):
            with self.subTest(setting=setting), self.assertRaisesRegex(V.SetupError, 'only pbvm2 and hermes may build'):
                self.run_build(setting)
        self.assertEqual((runner.calls, self.built, self.pooled), ([], [], []))

    def test_the_first_free_one_is_locked_for_this_build_and_freed(self):
        for sabotage in ('', 'broken'):
            with self.subTest(sabotage=sabotage):
                runner = Runner(self)
                self.built.clear()
                self.assertEqual(self.run_build(sabotage=sabotage), 'manifest')
                self.assertEqual(runner.calls, [('take', 'pbvm2', '40', PURPOSE), ('free', 'pbvm2')])
                self.assertEqual((self.built, self.pooled, runner.locked()), (['pbvm2'], [], []))

    def test_the_lock_is_held_while_it_builds_and_freed_when_the_build_fails(self):
        for problem in (V.SetupError('go build failed'), KeyboardInterrupt()):
            with self.subTest(problem=type(problem).__name__):
                runner = Runner(self)
                seen = []

                def fail(*a):
                    seen.append(runner.locked())
                    raise problem
                self.build_on = fail
                with self.assertRaises(type(problem)):
                    self.run_build()
                self.assertEqual((seen, runner.locked(), self.pooled), ([['pbvm2']], [], []))

    def test_a_held_one_is_passed_over(self):
        runner = Runner(self, held={'pbvm2'})
        self.run_build()
        self.assertEqual((self.built, runner.locked()), (['hermes'], []))
        self.assertNotIn(('free', 'pbvm2'), runner.calls)

    def test_none_free_falls_back_to_a_pool_runner(self):
        runner = Runner(self, held={'pbvm2', 'hermes'})
        self.run_build()
        self.assertEqual((self.pooled, self.built), (['linuxpool'], ['linuxpool-7']))
        self.assertEqual([call[0] for call in runner.calls], ['take', 'take'])

    def test_an_unusable_one_is_freed_and_passed_over_down_to_the_pool(self):
        for answer, why in (((0, ROOMY.replace('90000000', '5242879')), 'needs 5 GB'),
                            ((0, f'go version {GO} linux/amd64\nnonsense\n'), 'cannot be read'),
                            ((255, ''), 'did not answer'), (V.SetupError('ssh broke'), 'ssh broke')):
            with self.subTest(why=why):
                runner = Runner(self)
                self.answers = {'pbvm2': answer, 'hermes': answer}
                self.pooled.clear()
                self.said.clear()
                self.run_build()
                self.assertEqual((self.pooled, runner.locked()), (['linuxpool'], []))
                self.assertIn(why, ' '.join(self.said))

    def test_exactly_5_gb_is_enough(self):
        Runner(self)
        self.answers = {'pbvm2': (0, ROOMY.replace('90000000', '5242880'))}
        self.run_build()
        self.assertEqual(self.built, ['pbvm2'])

    def test_an_interrupt_during_the_check_frees_the_lock(self):
        runner = Runner(self)
        self.answers = {'pbvm2': KeyboardInterrupt()}
        with self.assertRaises(KeyboardInterrupt):
            self.run_build()
        self.assertEqual((runner.locked(), self.built, self.pooled), ([], [], []))

    def test_a_free_that_fails_is_said_and_keeps_the_build(self):
        Runner(self, free_code=1)
        self.assertEqual(self.run_build(), 'manifest')
        self.assertIn('COULD NOT FREE the runner lock on pbvm2', ' '.join(self.said))

    def test_a_pool_runner_that_will_not_free_keeps_the_build_and_hides_no_error(self):
        Runner(self)
        for problem in (AssertionError('runner free linuxpool-7 failed: x'), OSError('no runner tool'),
                        subprocess.TimeoutExpired('runner', 60), RuntimeError('anything')):
            with self.subTest(problem=type(problem).__name__):
                self.pool_claim.release.side_effect = problem
                self.said.clear()
                self.build_on = lambda *a: 'manifest'
                self.assertEqual(self.run_build(''), 'manifest')
                self.assertIn('COULD NOT FREE the runner lock on linuxpool-7', ' '.join(self.said))

                def fail(*a):
                    raise V.SetupError('go build failed')
                self.build_on = fail
                with self.assertRaisesRegex(V.SetupError, 'go build failed'):
                    self.run_build('')

    def test_an_own_host_that_will_not_free_hides_no_build_error(self):
        Runner(self, free_code=1)

        def fail(*a):
            raise V.SetupError('go build failed')
        self.build_on = fail
        with self.assertRaisesRegex(V.SetupError, 'go build failed'):
            self.run_build()
        self.assertIn('COULD NOT FREE', ' '.join(self.said))


class RejectedRunner(unittest.TestCase):
    """claim_prepared(), which build() takes its pool runner with."""

    def claim(self, prepare_error):
        claim = mock.Mock()
        claim.name = 'linuxpool-7'
        claim.release.side_effect = AssertionError('runner free linuxpool-7 failed: x')
        said = []
        with mock.patch.object(pool, 'candidates', return_value=['linuxpool-7']), \
                mock.patch.object(pool, 'try_claim', return_value=claim):
            def prepare(name):
                raise prepare_error
            try:
                pool.claim_prepared('linuxpool', 60, 'p', prepare, wait=0, log=said.append)
            finally:
                self.assertIn('COULD NOT FREE the runner lock on linuxpool-7', ' '.join(said))

    def test_a_failing_free_changes_neither_the_rejection_nor_the_error(self):
        with self.assertRaisesRegex(V.SetupError, 'no usable linuxpool runner.*no Go toolchain'):
            self.claim(V.SetupError('no Go toolchain'))
        with self.assertRaises(KeyboardInterrupt):
            self.claim(KeyboardInterrupt())


class StillNotGolden(unittest.TestCase):
    def test_no_device_peer_browser_or_cleanup_gets_them(self):
        with mock.patch.object(guard, 'configured_hostname', lambda alias: alias):
            for name in build.BUILD_HOSTS:
                with self.subTest(name=name):
                    for attempt in (lambda: guard.refuse_lane_alias(name), lambda: guard.require_golden(name, name),
                                    lambda: SshHost(name), lambda: SshHost(name, claimed_as=name),
                                    lambda: pool.golden_host(name), lambda: pool.try_claim(name, 'p')):
                        with self.assertRaisesRegex(V.SetupError, 'refusing'):
                            attempt()
                    refused = {}
                    self.assertEqual(pool.offered([name], refused), [])
                    self.assertIn(name, refused)

    def test_the_build_host_object_cannot_become_a_device(self):
        host = build.BuildHost('pbvm2')
        self.assertNotIsInstance(host, SshHost)
        self.assertFalse(hasattr(host, 'claimed_as'))
        with self.assertRaises(AttributeError):
            host.claimed_as = 'linuxpool-1'
        with self.assertRaisesRegex(V.SetupError, 'refusing'):
            guard.require_wipeable(host)
        with mock.patch.object(build.subprocess, 'run') as ran:
            device = LinuxDevice('x', P.LINUX, host, lambda result: None)
            for destroy in (device.purge, device.uninstall, device.cleanup, lambda: devices.ensure_clean(None, device)):
                with self.assertRaisesRegex(V.SetupError, 'refusing'):
                    destroy()
        ran.assert_not_called()

    def test_it_takes_no_other_name(self):
        for name in ('pbvm3', 'linuxpool-1', 'az-test', None):
            with self.assertRaises(V.SetupError):
                build.BuildHost(name)

    def test_only_build_py_knows_it(self):
        users = {str(path.relative_to(E2E)) for path in E2E.rglob('*.py') if 'selftests' not in path.parts
                 and re.search(r'BuildHost\b|take_build_host', path.read_text(encoding='utf-8'))}
        self.assertEqual(users, {'fixtures/build.py'})


class OwnDirectory(unittest.TestCase):
    """build_on() creates and removes its own directory, named for this process, and nothing else on the host."""

    def commands(self, rsync_code, sabotage=''):
        ran = []
        host = mock.Mock(alias='pbvm2')
        host.run.side_effect = lambda command, **k: ran.append(command) or Result(1, '', 'build broke', 0.0, command)

        def local(argv, **k):
            if argv[0] == 'rsync':
                return subprocess.CompletedProcess(argv, rsync_code, '', 'rsync broke')
            return subprocess.CompletedProcess(argv, 0, COMMIT + '\n', '')
        with mock.patch.object(build.subprocess, 'run', local), mock.patch.object(build, 'git'), \
                mock.patch.object(build, 'DSN_FILE') as dsn:
            dsn.read_bytes.return_value = b'not-a-real-dsn'
            with self.assertRaises(V.SetupError):
                build.build_on(host, COMMIT, 'https://api.example.test', sabotage)
        return ran

    def test_the_name_carries_the_process_and_goes_however_the_build_ends(self):
        for rsync_code in (1, 0):  # the source never arrives; the DSN cannot be placed
            for sabotage in ('', 'broken'):
                with self.subTest(rsync=rsync_code, sabotage=sabotage):
                    own = 'e2e-build-abc123def456' + (f'-{sabotage}' if sabotage else '') + f'-{os.getpid()}'
                    ran = self.commands(rsync_code, sabotage)
                    self.assertEqual(ran[0], f'rm -rf {own} && mkdir -p {own}')
                    self.assertEqual(ran[-1], f'rm -rf {own}')
                    self.assertEqual({found for command in ran for found in re.findall(r'e2e-build-[\w-]+', command)}, {own})

    def build_script(self, host):
        """The script build_on() sends `host`, which here fails it."""
        sent = []

        def run(command, **k):
            sent.append(command)
            failed = command.startswith('set -e; ')
            return Result(1 if failed else 0, '', '', 0.0, command)
        local = lambda argv, **k: subprocess.CompletedProcess(argv, 0, COMMIT + '\n', '')
        patches = [mock.patch.object(build.subprocess, 'run', local), mock.patch.object(build, 'git'),
                   mock.patch.object(build, 'DSN_FILE', **{'read_bytes.return_value': b'not-a-real-dsn'})]
        if isinstance(host, build.BuildHost):
            patches.append(mock.patch.object(build.BuildHost, 'run', lambda self, command, **k: run(command)))
        else:
            host.run.side_effect = run
        for patcher in patches:
            patcher.start()
        try:
            with self.assertRaisesRegex(V.SetupError, 'build failed'):
                build.build_on(host, COMMIT, 'https://api.example.test')
        finally:
            for patcher in reversed(patches):
                patcher.stop()
        scripts = [command for command in sent if command.startswith('set -e; ')]
        self.assertEqual(len(scripts), 1)
        self.assertNotIn('not-a-real-dsn', ' '.join(sent))
        return scripts[0]

    def test_a_build_host_builds_with_our_own_go_cache_and_leaves_the_shared_one_alone(self):
        script = self.build_script(build.BuildHost('pbvm2'))
        own = 'export GOCACHE="$HOME/.cache/e2e-go-build"; '
        self.assertIn(own, script)
        self.assertLess(script.index(own), script.index('build_devices.py'))
        self.assertNotRegex(script, r'chown|chmod|sudo|go-build\b(?<!e2e-go-build)|go clean')
        self.assertNotIn('GOCACHE', self.build_script(mock.Mock(alias='linuxpool-7')))

    def test_a_pool_runner_without_go_gets_the_exact_go_from_go_ensure_in_the_clone(self):
        script = self.build_script(mock.Mock(alias='linuxpool-7'))
        ensure = 'gobin=$(src/tools/go-ensure.sh) || exit; export PATH=$gobin:$PATH GOTOOLCHAIN=local; '
        self.assertIn(ensure, script)
        self.assertLess(script.index('git clone'), script.index(ensure))
        self.assertLess(script.index(ensure), script.index('go version'))
        self.assertLess(script.index(ensure), script.index('build_devices.py'))
        self.assertNotIn('hostedtoolcache', script)


if __name__ == '__main__':
    unittest.main()
