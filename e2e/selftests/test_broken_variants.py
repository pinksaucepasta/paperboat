"""G-25's broken candidates: each patch fits the source before and after the update gate, refuses source it does not
fit, and E2E_G25_VARIANT carries one name through build, cache, lock and verification."""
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
# the last commit before the update gate, the gate, and what this tree is on
REVISIONS = ('e72d86a255', '8b614f54c', 'HEAD')
OLD = 'dev-0123456789'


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
    def test_every_variant_commits_one_file_on_both_sides_of_the_gate(self):
        for revision in REVISIONS:
            for name in candidate.VARIANTS:
                with self.subTest(revision=revision, name=name):
                    file = candidate.file_of(name)
                    before = source(revision, file)
                    clone, git = clone_with(self, {file: before})
                    under_test = git('rev-parse', 'HEAD')
                    old = 'dev-' + git('rev-parse', '--short', under_test)
                    subprocess.run(['python3', '-I', candidate.__file__, str(clone), under_test, name], check=True,
                                   capture_output=True, timeout=60)
                    after = (clone / file).read_text()
                    self.assertEqual(git('rev-parse', 'HEAD^'), under_test)
                    self.assertEqual(git('diff', '--name-only', 'HEAD^', 'HEAD'), file)
                    undone = after
                    for anchor, new in candidate.edits(name, old):
                        self.assertEqual(after.count(new), 1)
                        undone = undone.replace(new, anchor)
                    self.assertEqual(undone, before)

    def test_every_missing_or_doubled_patch_point_is_refused(self):
        for revision in REVISIONS:
            for name in candidate.VARIANTS:
                text = source(revision, candidate.file_of(name))
                done = candidate.patched(text, name, OLD)
                wrong = [done]  # already patched
                for anchor, _ in candidate.edits(name, OLD):
                    wrong += [text.replace(anchor, ''), text + anchor]
                for index, broken in enumerate(wrong):
                    with self.subTest(revision=revision, name=name, case=index), self.assertRaises(ValueError):
                        candidate.patched(broken, name, OLD)

    def test_the_late_one_serves_first_and_only_hostd_exits(self):
        for revision in REVISIONS:
            with self.subTest(revision=revision):
                out = candidate.patched(source(revision, candidate.FILE), 'hostd-exits-late')
                # inside the hostd branch, in the background, before the call that serves
                branch = out[out.index(candidate.LATE_ANCHOR):]
                self.assertLess(branch.index('go func()'), branch.index('runHostd(ctx, args[1:], stdout)'))
                self.assertIn('time.Sleep(6 * time.Second)\n\t\t\tos.Exit(1)\n', branch)
                self.assertEqual(out.count('\t"time"\n'), 1)
                self.assertNotIn(candidate.PATCH, out)
        self.assertTrue(5 < candidate.LATE_SECONDS < 12)
        with self.assertRaisesRegex(ValueError, 'already imports time'):
            candidate.patched(source('HEAD', candidate.FILE).replace('\t"os"\n', '\t"time"\n\t"os"\n'),
                              'hostd-exits-late')

    def test_the_old_version_one_overrides_the_header_last(self):
        for revision in REVISIONS:
            with self.subTest(revision=revision):
                out = candidate.patched(source(revision, candidate.HEALTH_FILE), 'hostd-old-version', OLD)
                handler = out[out.index('func hostLivenessHandler('):]
                handler = handler[:handler.index('\n}\n')]
                ours = handler.index(f'writer.Header().Set("X-Paperboat-Version", "{OLD}")')
                self.assertEqual(handler.rfind('writer.Header().Set('), ours)  # no later Set can undo it
                self.assertLess(ours, handler.index(candidate.HEALTH_ANCHOR.strip()))

    def test_it_takes_only_a_dev_version_and_a_known_name(self):
        for version in ('', 'dev-', 'dev-xyz1234', 'dev-0123456"); os.Exit(1); ("'):
            with self.subTest(version=version), self.assertRaises(ValueError):
                candidate.edits('hostd-old-version', version)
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

    def test_unset_is_hostd_exits_and_another_name_is_refused(self):
        self.environment('')
        self.assertEqual(build.broken_name(), 'hostd-exits')
        for name in candidate.VARIANTS:
            os.environ['E2E_G25_VARIANT'] = name
            self.assertEqual(build.broken_name(), name)
        os.environ['E2E_G25_VARIANT'] = 'hostd-exit'
        with self.assertRaisesRegex(V.SetupError, 'the candidates are hostd-exits, '):
            build.broken_name()

    def test_a_cell_runs_all_three_and_the_variable_runs_one(self):
        self.environment('')
        self.assertEqual(build.rollback_variants(), ('hostd-exits', 'hostd-exits-late', 'hostd-old-version'))
        for platform in ('linux', 'macos', 'windows'):
            with mock.patch.object(build, 'broken', lambda name: name):
                self.assertEqual(list(g25.candidates(mock.Mock(platform=platform))), list(candidate.VARIANTS))
        os.environ['E2E_G25_VARIANT'] = 'hostd-old-version'
        self.assertEqual(build.rollback_variants(), ('hostd-old-version',))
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
                self.assertRaisesRegex(V.SetupError, 'candidate hostd-exits-late'):
            build.broken('hostd-exits-late')

    def test_each_is_built_locked_and_cached_under_its_own_name(self):
        good = artifacts_in(self.root / COMMIT / 'dev-a', COMMIT)
        self.environment('')
        for name in candidate.VARIANTS:
            os.environ['E2E_G25_VARIANT'] = name
            made = []

            def fake(commit, sabotage, old_version=''):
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

class OldVersionOfARelease(unittest.TestCase):
    def test_hostd_old_version_names_a_release_tag_and_refuses_a_garbage_version(self):
        out = candidate.edits('hostd-old-version', '2026.12.02.2')
        self.assertIn('"2026.12.02.2"', out[0][1])
        for bad in ('', 'latest', '2026.12', 'dev-xyz', '2026.12.02.2; rm -rf /'):
            with self.assertRaises(ValueError):
                candidate.edits('hostd-old-version', bad)
