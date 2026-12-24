"""G-25's rollback step: the broken candidate is the build under test plus one pinned patch, can never pass for the
build under test, and the step only passes when the product rolled back and left the old version working. The row code
is the real one; the machine, the peer and the clock are made up."""
import contextlib
import json
import os
from pathlib import Path
from types import SimpleNamespace
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e import __main__ as cli
from e2e.core import config, meta, verdict as V
from e2e.core.context import T
from e2e.fixtures import broken_candidate as candidate, build
from e2e.platforms import base
from e2e.suites.golden import g25_update as g25

COMMIT, PATCHED = 'a' * 40, 'b' * 40
LATEST, BROKEN_VERSION, SHA = '2026.11.30.2', 'dev-bbbbbbbbb', 'c' * 64
def rolled_back(failed_step):
    return json.dumps({'schema_version': '1.0', 'ok': False, 'error': {
        'code': 'update_rolled_back', 'failed_step': failed_step,
        'message': f'The new version did not become ready (failed step: {failed_step}), so the previous '
                   'version was restored and nothing was changed.'}})


# The failed_step words the live runs recorded per variant (2026-11-30 rollback runs, Linux).
ROLLED_BACK_BY_VARIANT = {
    'host-exits': rolled_back('the new version did not become ready; exit status 1'),
    'host-exits-late': rolled_back("the new version did not become ready; the new version's hostd did not keep running"),
    'host-never-ready': rolled_back('the new version did not become ready'),
}
ROLLED_BACK = ROLLED_BACK_BY_VARIANT['host-exits']


def temporary(case):
    directory = tempfile.TemporaryDirectory()
    case.addCleanup(directory.cleanup)
    return Path(directory.name)


def artifacts_in(directory, commit, **extra):
    directory.mkdir(parents=True, exist_ok=True)
    artifacts = {}
    for name in build.BINARIES:
        (directory / name).write_bytes(f'{name} {sorted(extra)}'.encode())
        artifacts[name] = {'sha256': build.digest(directory / name)}
    path = directory / 'manifest.json'
    path.write_text(json.dumps({'commit': commit, 'version': 'dev-x', 'artifacts': artifacts, **extra}))
    return path


class Patch(unittest.TestCase):
    def test_the_recipe_fits_this_source_and_breaks_only_the_host_child(self):
        source = (Path(config.REPO) / candidate.FILE) if (Path(config.REPO) / candidate.FILE).is_file() \
            else Path(__file__).resolve().parents[2] / candidate.FILE
        text = source.read_text()
        out = candidate.patched(text)
        self.assertIn(candidate.FUNCS[candidate.NAME], out)
        self.assertIn('the host child exits at once', out)
        self.assertNotIn(candidate.FUNC_ANCHOR, out)
        for wrong in (out, text.replace(candidate.FUNC_ANCHOR, ''), text + candidate.FUNC_ANCHOR):
            with self.assertRaises(ValueError):
                candidate.patched(wrong)

    def test_it_commits_exactly_that_file_on_top_of_the_commit_under_test(self):
        clone = temporary(self)

        def git(*arguments):
            return subprocess.run(['git', '-C', str(clone), '-c', 'user.name=t', '-c', 'user.email=t@invalid', *arguments],
                                  check=True, capture_output=True, text=True, timeout=60).stdout.strip()
        git('init', '--quiet')
        (clone / candidate.FILE).parent.mkdir(parents=True)
        (clone / candidate.FILE).write_text('package hostruntimecmd\n' + candidate.IMPORT_ANCHOR + candidate.FUNC_ANCHOR)
        git('add', '.')
        git('commit', '--quiet', '-m', 'under test')
        under_test = git('rev-parse', 'HEAD')
        with self.assertRaisesRegex(ValueError, 'not at the commit under test'):
            candidate.apply(clone, COMMIT)
        candidate.apply(clone, under_test)
        self.assertEqual(git('rev-parse', 'HEAD^'), under_test)
        self.assertEqual(git('diff', '--name-only', 'HEAD^', 'HEAD'), candidate.FILE)
        self.assertIn(candidate.FUNCS[candidate.NAME], (clone / candidate.FILE).read_text())


class Cache(unittest.TestCase):
    def setUp(self):
        self.root = temporary(self)
        patch = mock.patch.object(build, 'CACHE', self.root)
        patch.start()
        self.addCleanup(patch.stop)

    def broken_build(self):
        return artifacts_in(build.cache_of(COMMIT, candidate.NAME) / 'dev-b', COMMIT, sabotage=candidate.NAME,
                            patched_commit=PATCHED)

    def test_a_sabotaged_build_never_passes_for_the_build_under_test(self):
        broken = self.broken_build()
        self.assertIsNone(build.cached(COMMIT))
        self.assertEqual(build.cached(COMMIT, candidate.NAME), broken)
        with self.assertRaisesRegex(V.SetupError, 'sabotaged'):
            build.verify(broken, COMMIT)
        with mock.patch.object(build, 'target_commit', return_value=COMMIT), \
                self.assertRaisesRegex(V.SetupError, 'sabotaged'):
            build.ensure(self.root, ['linux'], broken)  # --build must refuse it too
        good = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT)
        self.assertEqual(build.cached(COMMIT), good)
        with self.assertRaisesRegex(V.SetupError, 'not sabotaged'):
            build.verify(good, COMMIT, candidate.NAME)

    def test_the_row_takes_only_a_candidate_of_the_very_commit_under_test(self):
        good, broken = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT), self.broken_build()
        with mock.patch.dict(os.environ, {'E2E_BUILD': str(good), 'E2E_BUILD_BROKEN': str(broken)}):
            self.assertEqual(build.broken(), broken)
        other = artifacts_in(self.root / 'other', 'd' * 40, sabotage=candidate.NAME)
        for value in (str(other), str(good)):
            with mock.patch.dict(os.environ, {'E2E_BUILD': str(good), 'E2E_BUILD_BROKEN': value}), \
                    self.assertRaises(V.SetupError):
                build.broken()
        # No operator-set E2E_BUILD_BROKEN at all: the harness finds the candidate it already built and cached
        # for this commit (broken_build above), with no per-cell compile.
        with mock.patch.dict(os.environ, {'E2E_BUILD': str(good)}), \
                mock.patch.dict(os.environ, {'E2E_BUILD_BROKEN': ''}, clear=False):
            self.assertEqual(build.broken(), broken)

    def test_the_sabotage_commit_probe_retries_an_empty_answer_and_names_a_dead_one(self):
        answers = [SimpleNamespace(code=0, stdout='', stderr=''), SimpleNamespace(code=255, stdout='', stderr='reset'),
                   SimpleNamespace(code=0, stdout=PATCHED + '\n', stderr='')]
        host = SimpleNamespace(alias='h', run=lambda command, timeout: answers.pop(0))
        with mock.patch.object(build.time, 'sleep'):
            self.assertEqual(build.sabotage_commit(host, 'r'), PATCHED)
            dead = SimpleNamespace(alias='h', run=lambda command, timeout: SimpleNamespace(code=255, stdout='', stderr='reset'))
            with self.assertRaisesRegex(V.SetupError, r'exit 255\): reset'):
                build.sabotage_commit(dead, 'r')

    def test_the_manifest_is_filed_under_the_commit_it_was_patched_on(self):
        path = self.root / 'manifest.json'
        path.write_text(json.dumps({'commit': PATCHED, 'version': 'dev-b', 'artifacts': {}}))
        build.mark_sabotaged(path, COMMIT, PATCHED, candidate.NAME)
        data = json.loads(path.read_text())
        self.assertEqual((data['commit'], data['patched_commit'], data['sabotage']), (COMMIT, PATCHED, candidate.NAME))
        for built, patched in ((COMMIT, COMMIT), (COMMIT, PATCHED), (PATCHED, '')):
            path.write_text(json.dumps({'commit': built}))
            with self.assertRaises(V.SetupError):
                build.mark_sabotaged(path, COMMIT, patched, candidate.NAME)

    def test_the_builder_patches_its_clone_and_builds_that_revision(self):
        ran, sent = [], []

        class Builder:
            alias = 'linuxpool-1'

            def run(self, command, timeout=60, input=None):
                ran.append(command)
                sent.append(input)
                return base.Result(1 if 'build_devices.py' in command else 0, '', '', 1.0, command)
        dsn = self.root / 'dsn'
        dsn.write_text('unused')
        done = mock.Mock(returncode=0, stdout=COMMIT, stderr='')
        for sabotage in ('', candidate.NAME):
            ran.clear(), sent.clear()
            with mock.patch.object(build, 'DSN_FILE', dsn), mock.patch.object(build, 'git'), \
                    mock.patch.object(build.subprocess, 'run', return_value=done), \
                    self.assertRaisesRegex(V.SetupError, 'build failed'):
                build.build_on(Builder(), COMMIT, 'https://api.example.test', sabotage)
            script = next(command for command in ran if 'build_devices.py' in command)
            if sabotage:
                self.assertIn(Path(candidate.__file__).read_bytes(), sent)
                self.assertLess(script.index(f'sabotage.py" "$PWD/src" {COMMIT}'), script.index('build_devices.py'))
                self.assertIn('--revision "$(git -C src rev-parse HEAD)"', script)
            else:
                self.assertIn(f'--revision {COMMIT} ', script)
                self.assertNotIn('sabotage', script)

    def test_a_failed_ssh_after_the_build_names_its_exit_and_stderr(self):
        class Builder:
            alias = 'linuxpool-1'

            def run(self, command, timeout=60, input=None):
                failed = command.startswith('basename')
                return base.Result(255 if failed else 0, '', 'ssh: connect to host x port 22: Connection refused' if failed else '',
                                   1.0, command)
        dsn = self.root / 'dsn'
        dsn.write_text('unused')
        done = mock.Mock(returncode=0, stdout=COMMIT, stderr='')
        with mock.patch.object(build, 'DSN_FILE', dsn), mock.patch.object(build, 'git'), \
                mock.patch.object(build.subprocess, 'run', return_value=done), \
                self.assertRaisesRegex(V.SetupError, r'no build directory on linuxpool-1 \(exit 255\).*Connection refused'):
            build.build_on(Builder(), COMMIT, 'https://api.example.test', '')

    def test_only_a_run_with_a_row_that_needs_it_builds_the_candidate(self):
        self.addCleanup(build._broken.clear)
        for tests, wanted in (('G-25', list(candidate.VARIANTS)), ('G-04', [])):
            build._broken.clear()
            asked, seen, given = [], [], []
            with mock.patch.object(build, 'ensure', return_value=Path('/nonexistent/manifest.json')), \
                    mock.patch.object(build, 'ensure_broken', lambda m, name: asked.append(name) or f'/none/{name}'), \
                    mock.patch('e2e.fixtures.poolwatch.Starter', lambda *a: contextlib.nullcontext()), \
                    mock.patch.object(cli.runner, 'run', lambda run_dir, *a, broken_env=None, **_: (run_dir / 'report.md')
                                      .write_text('') or seen.append(os.environ.get('E2E_BUILD_BROKEN')) or
                                      given.append(broken_env and broken_env()) or []), \
                    mock.patch.object(cli.V, 'worst', return_value=V.PASS), mock.patch('builtins.print'), \
                    mock.patch.dict(os.environ, {'E2E_BUILD_BROKEN': '/stale/of/another/run', 'E2E_G25_VARIANT': '',
                                                'E2E_EGRESS_ECHO_URL': 'https://echo.example.test'}):
                cli.main(['run', '--tests', tests, '--copies', '1', '--run-dir', str(temporary(self))])
            self.assertEqual(asked, wanted, tests)
            self.assertEqual(seen, [None], tests)  # never exported to the cells before they start: the runner hands it over
            self.assertEqual(given, [{'E2E_BUILD_BROKEN': os.pathsep.join(f'/none/{name}' for name in wanted)}], tests)


class Clock:
    def __init__(self):
        self.now = 1000.0

    def monotonic(self):
        return self.now

    def sleep(self, seconds):
        self.now += seconds


class Machine:
    """The machine after `pb update --from`; by default the product behaves."""
    os, is_windows, label = 'linux', False, 'the machine'

    def __init__(self, clock, **product):
        self.clock, self.ran, self.removed = clock, [], []
        self.update = (1, ROLLED_BACK)
        self.version, self.pids, self.sha = LATEST, [501], SHA
        self.__dict__.update(product)

    def stage_build(self, manifest, destination):
        return destination

    def sha256(self, path):
        return self.sha

    def sh(self, script, **_):
        self.removed.append(script)
        return base.Result(0, '', '')

    def pb(self, *args, timeout=60, **_):
        self.ran.append(args)
        if args[:2] == ('update', '--from'):
            if '/pb-again-' in args[2]:  # the second update, after the rollbacks
                return base.Result(0, json.dumps({'ok': True, 'data': {'result': 'updated'}}), '')
            self.clock.sleep(40)
            reply = self.update.pop(0) if isinstance(self.update, list) and len(self.update) > 1 else \
                (self.update[0] if isinstance(self.update, list) else self.update)
            return base.Result(reply[0], reply[1], '')
        if args[0] == '--version':
            return base.Result(0, f'pb {self.version}\n', '')
        data = {'version': self.version} if args[0] == 'version' else {'cli_version': self.version}
        return base.Result(0, json.dumps({'ok': True, 'data': data}), '')

    def echo(self, text):
        return ['echo', text]

    def host_state(self):
        pid = self.pids.pop(0) if len(self.pids) > 1 else self.pids[0]
        serving = getattr(self, 'host_pids', None) or [pid]
        return {'pid': pid, 'detail': f'paperboatd.service active/running MainPID={pid}; host child pids {serving}'}


class BuildMode(unittest.TestCase):
    def run_row(self, mode):
        events = []
        directory = temporary(self)
        test = meta.Test('G-25', 'self test', ('linux',), ('x',), 60, (), {'x': 'x'}, False, __name__, g25.run)
        t = T(test, 'linux', 'selftest', 1, directory / 'cell')

        class Device:
            os, is_windows, name, machine_id = 'linux', False, '', ''

            def install_build(self, manifest):
                events.append(f'install {manifest}')
                return base.Result(0, '', '')

            def pair(self, name, token):
                events.append('pair')
                return base.Result(0, '', '')

            def echo(self, text):
                return ['echo', text]
        peer = mock.Mock(pb=lambda *a, **k: events.append('exec') or base.Result(0, 'ready\n', ''))
        account = mock.Mock(**{'enrollment_token.return_value': 'enrollment-token-of-the-selftest'})
        t.account, t.machine, t.device = lambda *a: account, lambda *a, **k: peer, lambda *a, **k: Device()
        released = AssertionError('the build mode must not touch published releases')
        with mock.patch.dict(os.environ, {g25.ROLLBACK_ONLY: mode}), \
                mock.patch.object(build, 'broken', lambda name: f'broken-{name}'), \
                mock.patch.dict(os.environ, {'E2E_G25_VARIANT': ''}), \
                mock.patch.object(build, 'manifest', return_value='build-manifest'), \
                mock.patch.object(build, 'check_published', side_effect=released), \
                mock.patch.object(build, 'release_before', side_effect=released), \
                mock.patch.object(g25, 'manifest_version', return_value='dev-aaaaaaaaa'), \
                mock.patch.object(g25.devices, 'published_install', side_effect=released), \
                mock.patch.object(g25.devices, 'published_paired_install', side_effect=released), \
                mock.patch.object(g25.devices, 'wait_online', return_value={'id': 'machine_1'}), \
                mock.patch.object(g25.common, 'sign_in'), \
                mock.patch.object(g25.lifecycle, 'expect_version', lambda t, d, v: events.append(f'version {v}')), \
                mock.patch.object(g25.lifecycle, 'host_up', lambda t, d, **k: events.append('host up')), \
                mock.patch.object(g25, 'broken_update_rolls_back',
                                  lambda t, p, d, name, version, manifests: events.append(
                                      f'rollback {version} {" ".join(manifests.values())}')):
            g25.run(t)
        return events, t

    def test_it_installs_the_build_proves_it_healthy_and_runs_only_the_rollback(self):
        events, t = self.run_row('build')
        self.assertEqual(events, ['install build-manifest', 'pair', 'version dev-aaaaaaaaa', 'host up', 'exec',
                                  'rollback dev-aaaaaaaaa ' + ' '.join(f'broken-{n}' for n in candidate.VARIANTS)])
        self.assertIn('NOT run', t.notes['g25_mode'])

    def test_any_other_value_is_refused_and_unset_runs_the_whole_row(self):
        with self.assertRaisesRegex(V.SetupError, 'the only value is "build"'):
            self.run_row('1')
        with self.assertRaisesRegex(AssertionError, 'must not touch published releases'):
            self.run_row('')


class Step(unittest.TestCase):
    EXEC, HOST, VERSION, UPDATE = 'pb exec works', 'previous generation serves alone', 'version is unchanged', 'says it rolled back'

    def run_step(self, answers_after=0, variants=(candidate.NAME,), **product):
        if 'update' not in product and len(variants) > 1:
            product['update'] = [(1, ROLLED_BACK_BY_VARIANT[name]) for name in variants]
        clock = Clock()
        directory = temporary(self)
        manifest = artifacts_in(directory / 'build', COMMIT, sabotage=candidate.NAME)
        data = json.loads(manifest.read_text())
        data['version'] = BROKEN_VERSION
        data['artifacts']['pb-linux-amd64']['sha256'] = SHA
        manifest.write_text(json.dumps(data))
        test = meta.Test('G-25', 'self test', ('linux',), ('x',), 60, (), {'x': 'x'}, False, __name__, g25.run)
        t = T(test, 'linux', 'selftest', 1, directory / 'cell')
        machine = Machine(clock, **product)
        start = clock.now

        def peer_pb(*args, timeout=60):
            up = answers_after is not None and clock.now - start >= 40 + answers_after
            return base.Result(0, 'rolled-back\n', '') if up else base.Result(1, '', 'machine unreachable')
        peer = mock.Mock(pb=peer_pb)
        with mock.patch('time.monotonic', clock.monotonic), mock.patch('time.sleep', clock.sleep), \
                mock.patch.object(build, 'manifest', return_value=manifest):
            g25.broken_update_rolls_back(t, peer, machine, 'g25-box', LATEST, {name: manifest for name in variants})
        return t, machine, [step['step'] for step in t.failed_steps]

    def failed(self, steps, *wanted):
        self.assertEqual(len(steps), len(wanted), steps)
        for step, part in zip(steps, wanted):
            self.assertIn(part, step)

    def test_a_product_that_rolls_back_passes_and_the_times_are_kept(self):
        t, machine, steps = self.run_step(answers_after=6)
        self.assertEqual(steps, [])
        update = next(args for args in machine.ran if args[:2] == ('update', '--from'))
        self.assertEqual(update[3:], ('--force', '--json'))
        self.assertTrue(update[2].startswith('/tmp/pb-rollback-'))
        self.assertEqual(t.notes['rollback_update_seconds host-exits'], 40)
        self.assertGreaterEqual(t.notes['rollback_exec_seconds host-exits'], 6)
        self.assertGreaterEqual(t.notes['rollback_host_proven_seconds host-exits'], 12)
        again = self.updates(machine)[-1]
        self.assertTrue(again[2].startswith('/tmp/pb-again-'), again)
        for _, action in t._cleanups:
            action()
        self.assertCountEqual(machine.removed, [f'rm -f {update[2]}', f'rm -f {again[2]}'])

    def updates(self, machine):
        return [args for args in machine.ran if args[:2] == ('update', '--from')]

    def test_every_candidate_runs_when_each_is_rolled_back(self):
        t, machine, steps = self.run_step(variants=candidate.VARIANTS)
        self.assertEqual(steps, [])
        self.assertEqual(len(self.updates(machine)), 4)  # the three candidates, then the second update
        self.assertNotIn('rollback_candidates_not_run', t.notes)
        for name in candidate.VARIANTS:
            self.assertIn(f'rollback_update_seconds {name}', t.notes)

    def test_a_wrong_answer_on_an_intact_machine_does_not_hide_the_others(self):
        _, machine, steps = self.run_step(variants=candidate.VARIANTS, update=(0, '{"ok":true}'))
        self.assertEqual(len(self.updates(machine)), 3)
        self.failed(steps, self.UPDATE, self.UPDATE, self.UPDATE)
        for step, why in zip(steps, ('exits at once', 'exits 6 s after', 'never becomes ready')):
            self.assertIn(why, step)

    def test_a_machine_left_changed_judges_no_further_candidate(self):
        for broken in ({'version': BROKEN_VERSION}, {'pids': [0]}):
            with self.subTest(broken=list(broken)):
                t, machine, _ = self.run_step(variants=candidate.VARIANTS, **broken)
                self.assertEqual(len(self.updates(machine)), 1)
                self.assertIn('host-exits-late, host-never-ready: host-exits did not leave',
                              t.notes['rollback_candidates_not_run'])

    def test_a_rolled_back_error_naming_another_variants_failure_fails(self):
        wrong = [(1, ROLLED_BACK_BY_VARIANT[name]) for name in ('host-never-ready', 'host-exits', 'host-exits-late')]
        _, machine, steps = self.run_step(variants=candidate.VARIANTS, update=wrong)
        self.assertEqual(3, len(self.updates(machine)))
        self.failed(steps, self.UPDATE, self.UPDATE, self.UPDATE)

    def test_the_failed_step_words_of_the_live_runs_match_their_variant(self):
        live = {
            'host-exits': 'the new version did not become ready; exit status 1',
            'host-exits-late': "the new version did not become ready; the new version's hostd did not keep running",
            'host-never-ready': 'the new version did not become ready',
        }
        for variant, step in live.items():
            self.assertEqual('', g25.failed_step_problem(variant, {'failed_step': step, 'message': ''}), variant)
            for other in live:
                if other != variant:
                    self.assertTrue(g25.failed_step_problem(other, {'failed_step': step, 'message': ''}),
                                    f'{step!r} must not pass for {other}')
        self.assertTrue(g25.failed_step_problem('host-exits', {'failed_step': '', 'message': 'boom'}))
        self.assertTrue(g25.failed_step_problem('host-exits-late', {'failed_step': 'install Paperboat machine guard'}))

    def test_a_leftover_host_child_generation_fails(self):
        _, _, steps = self.run_step(host_pids=[501, 777])
        self.failed(steps, self.HOST)

    def test_host_child_pids_reads_every_platforms_detail(self):
        self.assertEqual([501], g25.host_child_pids('paperboatd.service active/running MainPID=9; host child pids [501]'))
        self.assertEqual([501, 777], g25.host_child_pids('host child pids [501, 777]'))
        self.assertEqual([], g25.host_child_pids('host child pids []'))
        self.assertEqual([42], g25.host_child_pids('host child processes in the container: [42]'))

    def test_success_reported_for_a_dead_host_child_fails(self):
        _, _, steps = self.run_step(update=(0, json.dumps({'ok': True, 'data': {}})))
        self.failed(steps, self.UPDATE)

    def test_a_refusal_that_never_switched_is_not_a_rollback(self):
        for refusal in ('update_source_unreadable', 'update_busy', 'rollback_incomplete', 'operation_failed'):
            _, _, steps = self.run_step(update=(1, json.dumps({'ok': False, 'error': {'code': refusal}})))
            self.failed(steps, self.UPDATE)
        _, _, steps = self.run_step(update=(1, 'pb: something broke'))
        self.failed(steps, self.UPDATE)

    def test_discoverys_outcome_host_child_down_fails_even_when_the_rest_looks_fine(self):
        _, _, steps = self.run_step(pids=[0])
        self.failed(steps, self.HOST)

    def test_a_host_child_that_keeps_being_restarted_fails(self):
        _, _, steps = self.run_step(pids=list(range(100, 200)))
        self.failed(steps, self.HOST)

    def test_exec_later_than_30_s_or_never_fails(self):
        for answers_after in (31, None):
            _, _, steps = self.run_step(answers_after=answers_after)
            self.failed(steps, self.EXEC)

    def test_a_changed_version_fails_and_every_other_check_still_runs(self):
        _, _, steps = self.run_step(version=BROKEN_VERSION, pids=[0], answers_after=None, update=(0, '{"ok":true}'))
        self.failed(steps, self.UPDATE, self.EXEC, self.HOST, self.VERSION)

    def test_a_copy_that_is_not_the_candidate_is_a_setup_failure(self):
        with self.assertRaisesRegex(V.CheckFailed, 'not a binary of the broken candidate'):
            self.run_step(sha='0' * 64)

    def test_the_row_declares_the_candidate_and_runs_the_step_after_the_good_update(self):
        test = meta.collect()['G-25']
        self.assertIn('broken-candidate', test.needs)
        self.assertEqual(test.timeout, 3600)
        self.assertEqual(set(g25.WHY), set(candidate.VARIANTS))


if __name__ == '__main__':
    unittest.main()
