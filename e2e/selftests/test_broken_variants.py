"""G-25's broken candidates: each patch fits the host child's fault seam, refuses source it does not fit, and
E2E_G25_VARIANT carries one name through build, cache, lock and verification."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest import mock

from e2e.core import verdict as V
from e2e.fixtures import broken_candidate as candidate, build
from e2e.platforms import base
from e2e.selftests.test_rollback import COMMIT, PATCHED, artifacts_in, temporary
from e2e.suites.golden import g25_update as g25

REPOSITORY = Path(__file__).resolve().parents[2]
REVISIONS = ('HEAD',)  # what this tree is on: the seam (hostruntimecmd.E2EHostChildFault) exists only in the one-service layout


def source(revision, file):
    """`file` at `revision`; skips only where there is no history to read it from (a copy without .git)."""
    if revision == 'HEAD' and (REPOSITORY / file).is_file():
        return (REPOSITORY / file).read_text()
    done = subprocess.run(['git', '-C', str(REPOSITORY), 'show', f'{revision}:{file}'], capture_output=True, text=True,
                          timeout=60, check=False)
    if done.returncode:
        raise unittest.SkipTest(f'{revision}:{file} cannot be read here')
    return done.stdout


def clone_with(case, files):
    clone = temporary(case)

    def git(*arguments):
        return subprocess.run(['git', '-C', str(clone), '-c', 'user.name=t', '-c', 'user.email=t@invalid', *arguments],
                              check=True, capture_output=True, text=True, timeout=60).stdout.strip()
    git('init', '--quiet')
    for file, text in files.items():
        (clone / file).parent.mkdir(parents=True, exist_ok=True)
        (clone / file).write_text(text)
    git('add', '.')
    git('commit', '--quiet', '-m', 'under test')
    return clone, git


class Patches(unittest.TestCase):
    def test_every_variant_commits_one_file(self):
        for revision in REVISIONS:
            for name in candidate.VARIANTS:
                with self.subTest(revision=revision, name=name):
                    file = candidate.file_of(name)
                    before = source(revision, file)
                    clone, git = clone_with(self, {file: before})
                    under_test = git('rev-parse', 'HEAD')
                    subprocess.run(['python3', '-I', candidate.__file__, str(clone), under_test, name], check=True,
                                   capture_output=True, timeout=60)
                    after = (clone / file).read_text()
                    self.assertEqual(git('rev-parse', 'HEAD^'), under_test)
                    self.assertEqual(git('diff', '--name-only', 'HEAD^', 'HEAD'), file)
                    undone = after
                    for anchor, new in candidate.edits(name):
                        self.assertEqual(after.count(new), 1)
                        undone = undone.replace(new, anchor)
                    self.assertEqual(undone, before)

    def test_every_missing_or_doubled_patch_point_is_refused(self):
        for revision in REVISIONS:
            for name in candidate.VARIANTS:
                text = source(revision, candidate.file_of(name))
                done = candidate.patched(text, name)
                wrong = [done]  # already patched
                for anchor, _ in candidate.edits(name):
                    wrong += [text.replace(anchor, ''), text + anchor]
                for index, broken in enumerate(wrong):
                    with self.subTest(revision=revision, name=name, case=index), self.assertRaises(ValueError):
                        candidate.patched(broken, name)

    def test_each_one_fails_the_host_child_before_anything_serves_and_the_late_one_waits_first(self):
        for revision in REVISIONS:
            with self.subTest(revision=revision):
                text = source(revision, candidate.FILE)
                for name in candidate.VARIANTS:
                    out = candidate.patched(text, name)
                    self.assertIn(f'{candidate.MARK}: the host child', out)
                    self.assertEqual(out.count('return errors.New('), 1)
                    self.assertEqual(out.count('func E2EHostChildFault('), 1)
                late = candidate.patched(text, 'host-exits-late')
                self.assertEqual(late.count('\t"time"\n'), 1)
                self.assertLess(late.index('time.After(6 * time.Second)'), late.index('return errors.New('))
        self.assertTrue(5 < candidate.LATE_SECONDS < 12)

    def test_it_takes_only_a_known_name(self):
        for name in ('', 'degraded', '../x'):
            with self.assertRaises(ValueError):
                candidate.file_of(name)


class Selected(unittest.TestCase):
    def setUp(self):
        self.root = temporary(self)
        patch = mock.patch.object(build, 'CACHE', self.root)
        patch.start()
        self.addCleanup(patch.stop)

    def environment(self, value, **more):
        patcher = mock.patch.dict(os.environ, {'E2E_G25_VARIANT': value, **more})
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_unset_is_host_exits_and_another_name_is_refused(self):
        self.environment('')
        self.assertEqual(build.broken_name(), 'host-exits')
        for name in candidate.VARIANTS:
            os.environ['E2E_G25_VARIANT'] = name
            self.assertEqual(build.broken_name(), name)
        os.environ['E2E_G25_VARIANT'] = 'host-exit'
        with self.assertRaisesRegex(V.SetupError, 'the candidates are host-exits, '):
            build.broken_name()

    def test_a_cell_runs_all_three_and_the_variable_runs_one(self):
        self.environment('')
        self.assertEqual(build.rollback_variants(), ('host-exits', 'host-exits-late', 'host-never-ready'))
        for platform in ('linux', 'macos', 'windows'):
            with mock.patch.object(build, 'broken', lambda name: name):
                self.assertEqual(list(g25.candidates(mock.Mock(platform=platform))), list(candidate.VARIANTS))
        os.environ['E2E_G25_VARIANT'] = 'host-never-ready'
        self.assertEqual(build.rollback_variants(), ('host-never-ready',))
        os.environ['E2E_G25_VARIANT'] = 'all'
        with self.assertRaises(V.SetupError):
            build.rollback_variants()

    def test_the_row_takes_each_exported_candidate_by_name(self):
        good = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT)
        made = [artifacts_in(build.cache_of(COMMIT, name) / 'dev-b', COMMIT, sabotage=name, patched_commit=PATCHED)
                for name in candidate.VARIANTS]
        with mock.patch.dict(os.environ, {'E2E_BUILD': str(good),
                                          'E2E_BUILD_BROKEN': os.pathsep.join(map(str, made))}):
            for name, path in zip(candidate.VARIANTS, made):
                self.assertEqual(build.broken(name), path)
        with mock.patch.dict(os.environ, {'E2E_BUILD': str(good), 'E2E_BUILD_BROKEN': str(made[0])}), \
                self.assertRaisesRegex(V.SetupError, 'candidate host-exits-late'):
            build.broken('host-exits-late')

    def test_each_is_built_locked_and_cached_under_its_own_name(self):
        good = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT)
        self.environment('')
        for name in candidate.VARIANTS:
            os.environ['E2E_G25_VARIANT'] = name
            made = []

            def fake(commit, sabotage):
                made.append((commit, sabotage))
                return artifacts_in(build.cache_of(commit, sabotage) / 'dev-b', commit, sabotage=sabotage,
                                    patched_commit=PATCHED)
            with mock.patch.object(build, 'build', fake):
                first = build.ensure_broken(good)
                self.assertEqual(build.ensure_broken(good), first)
            self.assertEqual(made, [(COMMIT, name)])  # built once, not taken from another variant's cache
            self.assertIn(f'sabotage-{name}', str(first))
            self.assertTrue((self.root / f'.lock-{COMMIT}-{name}').is_file())
            with mock.patch.dict(os.environ, {'E2E_BUILD': str(good), 'E2E_BUILD_BROKEN': str(first)}):
                self.assertEqual(build.broken(), first)
                other = next(value for value in candidate.VARIANTS if value != name)
                with mock.patch.dict(os.environ, {'E2E_G25_VARIANT': other}), \
                        self.assertRaisesRegex(V.SetupError, 'does not name'):
                    build.broken()

    def test_a_cell_without_the_export_builds_it_once_itself(self):
        # No E2E_BUILD_BROKEN (a standalone cell, or the runner's background build failed): broken() finds/builds
        # the candidate for the E2E_BUILD commit itself, cached and locked, never per cell.
        self.addCleanup(build._broken.clear)
        build._broken.clear()
        good = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT)
        made = []

        def fake(commit, sabotage):
            made.append((commit, sabotage))
            return artifacts_in(build.cache_of(commit, sabotage) / 'dev-b', commit, sabotage=sabotage,
                                patched_commit=PATCHED)
        env = {k: v for k, v in os.environ.items() if k not in ('E2E_BUILD_BROKEN', 'E2E_G25_VARIANT')}
        env['E2E_BUILD'] = str(good)
        with mock.patch.dict(os.environ, env, clear=True), mock.patch.object(build, 'build', fake):
            self.assertEqual(build.broken('host-exits-late'), build.cache_of(COMMIT, 'host-exits-late') / 'dev-b' / 'manifest.json')
            self.assertEqual(build.broken('host-exits-late'), build.cache_of(COMMIT, 'host-exits-late') / 'dev-b' / 'manifest.json')
        self.assertEqual(made, [(COMMIT, 'host-exits-late')])

    def test_a_builder_older_than_go_version_is_refused_before_it_builds(self):
        # The stacked run: a go1.27.4 builder passed the old go1.27 check, then build_devices.py failed against
        # go.work's floor, and the cell only heard E2E_BUILD_BROKEN was unnamed.
        for stdout, too_old in (('go version go1.27.4 linux/amd64', True),
                                ('go version go1.27.5 linux/amd64', False),
                                ('go version go1.27.9 linux/amd64', False),
                                ('go version go1.28.0 linux/amd64', False),
                                ('', True), ('no go here', True)):
            with self.subTest(stdout=stdout):
                self.assertEqual(build.go_too_old(stdout), too_old)
        host = mock.Mock(alias='pbvm2')
        host.run.return_value = base.Result(0, 'go version go1.27.4 linux/amd64\n* 1000 1', '', 1.0, 'check')
        self.assertIn('go1.27.4', build.unusable(host))

    def test_the_builder_is_told_which_patch(self):
        dsn = self.root / 'dsn'
        dsn.write_text('unused')
        done = mock.Mock(returncode=0, stdout=COMMIT, stderr='')
        for name in candidate.VARIANTS:
            ran = []
            host = mock.Mock(alias='linuxpool-1')
            host.run.side_effect = lambda command, **k: ran.append(command) or base.Result(
                1 if 'build_devices.py' in command else 0, '', '', 1.0, command)
            with mock.patch.object(build, 'DSN_FILE', dsn), mock.patch.object(build, 'git'), \
                    mock.patch.object(build.subprocess, 'run', return_value=done), \
                    self.assertRaisesRegex(V.SetupError, 'build failed'):
                build.build_on(host, COMMIT, 'https://api.example.test', name)
            script = next(command for command in ran if 'build_devices.py' in command)
            self.assertIn(f'sabotage.py" "$PWD/src" {COMMIT} {name}; ', script)


if __name__ == '__main__':
    unittest.main()
