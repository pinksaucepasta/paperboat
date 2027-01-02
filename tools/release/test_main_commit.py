"""main_commit.py against real git repositories: only a commit that origin/main holds, fetched now, passes."""
import importlib.util
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

spec = importlib.util.spec_from_file_location('main_commit', Path(__file__).with_name('main_commit.py'))
main_commit = importlib.util.module_from_spec(spec)
spec.loader.exec_module(main_commit)

ENV = dict(os.environ, GIT_AUTHOR_NAME='t', GIT_AUTHOR_EMAIL='t@example.test', GIT_COMMITTER_NAME='t',
           GIT_COMMITTER_EMAIL='t@example.test', GIT_CONFIG_GLOBAL=os.devnull, GIT_CONFIG_NOSYSTEM='1')


def git(repo, *args):
    return subprocess.run(['git', *args], cwd=repo, env=ENV, capture_output=True, text=True, check=True).stdout.strip()


class RequireTest(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.root = Path(directory.name)
        self.origin, self.author, self.clone = self.root / 'origin.git', self.root / 'author', self.root / 'clone'
        git(self.root, 'init', '-q', '--bare', '-b', 'main', str(self.origin))
        git(self.root, 'clone', '-q', str(self.origin), str(self.author))
        self.first = self.commit(self.author, 'server/main.go')
        git(self.author, 'push', '-q', 'origin', 'HEAD:main')
        git(self.root, 'clone', '-q', str(self.origin), str(self.clone))

    def commit(self, repo, path):
        (repo / path).parent.mkdir(parents=True, exist_ok=True)
        with open(repo / path, 'a') as out:
            out.write('x\n')
        git(repo, 'add', '-A')
        git(repo, 'commit', '-qm', path)
        return git(repo, 'rev-parse', 'HEAD')

    def refused(self, commit, text='not on origin/main'):
        with self.assertRaisesRegex(main_commit.NotOnMain, text):
            main_commit.require(commit, self.clone)

    def test_commits_main_holds_pass_even_before_the_clone_has_fetched_them(self):
        self.assertEqual(main_commit.require(self.first, self.clone), self.first)
        later = self.commit(self.author, 'edge/main.go')
        git(self.author, 'push', '-q', 'origin', 'HEAD:main')
        git(self.clone, 'fetch', '-q', str(self.author), 'main')  # the object, without moving origin/main
        self.assertEqual(main_commit.require(later, self.clone), later)
        self.assertEqual(main_commit.require(self.first, self.clone), self.first)  # an older commit of main

    def test_a_local_commit_and_a_pushed_branch_are_refused(self):
        local = self.commit(self.clone, 'relay/main.go')
        self.refused(local)
        git(self.clone, 'push', '-q', 'origin', 'HEAD:refs/heads/feature')
        self.refused(local)

    def test_a_local_branch_or_tag_named_origin_main_does_not_count(self):
        local = self.commit(self.clone, 'helper/main.go')
        git(self.clone, 'branch', 'origin/main', local)
        git(self.clone, 'tag', 'origin/main', local)
        self.refused(local)

    def test_a_commit_main_was_rewound_off_is_refused_after_the_fetch(self):
        gone = self.commit(self.author, 'shared/x.go')
        git(self.author, 'push', '-q', 'origin', 'HEAD:main')
        self.assertEqual(main_commit.require(gone, self.clone), gone)
        git(self.author, 'push', '-q', '-f', 'origin', self.first + ':main')
        self.refused(gone)

    def test_an_unreachable_origin_refuses_even_a_commit_of_the_stale_origin_main(self):
        shutil.rmtree(self.origin)
        self.refused(self.first, 'git fetch origin main failed')

    def test_names_short_shas_and_unknown_are_refused(self):
        for value in ('', None, 'main', 'HEAD', self.first[:12], 'unknown', '0' * 40, '-' + 'a' * 39):
            self.refused(value)

    def test_the_command_checks_then_prints_the_sha_or_the_build_context(self):
        for tree in ('console', 'marketing', 'tools'):
            self.commit(self.author, tree + '/file')
        (self.author / 'tools' / 'release').mkdir()
        shutil.copy(main_commit.__file__, self.author / 'tools' / 'release' / 'main_commit.py')
        git(self.author, 'add', '-A')
        git(self.author, 'commit', '-qm', 'checker')
        git(self.author, 'push', '-q', 'origin', 'HEAD:main')
        git(self.clone, 'pull', '-q')
        script = str(self.clone / 'tools' / 'release' / 'main_commit.py')
        run = lambda *args: subprocess.run([sys.executable, script, *args], env=ENV, capture_output=True, cwd=self.root)
        head = git(self.clone, 'rev-parse', 'HEAD')
        done = run('check', 'HEAD')
        self.assertEqual((done.returncode, done.stdout.decode().strip()), (0, head))
        names = tarfile.open(fileobj=io.BytesIO(run('archive', head).stdout)).getnames()
        self.assertIn('server/main.go', names)
        self.assertFalse([n for n in names if n.split('/')[0] in ('console', 'marketing', 'tools')])
        self.commit(self.clone, 'server/main.go')
        for args in (('check', 'HEAD'), ('archive', 'HEAD'), ('check', 'no-such')):
            done = run(*args)
            self.assertEqual((done.returncode, done.stdout), (1, b''), args)
            self.assertIn(b'not on origin/main', done.stderr)

    def test_pbh_is_packaged_only_from_a_clean_checkout_of_main_and_stamped_with_that_commit(self):
        repo = Path(__file__).resolve().parents[2]
        for source in ('tools/release/main_commit.py', 'helper/deploy/package-selfhost.sh', 'helper/deploy/build-pbh.sh'):
            (self.author / source).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(repo / source, self.author / source)
        for name in ('.gitignore', 'LICENSE', 'relay/tailscale-module/LICENSE', 'shared/notices/notices.go'):
            (self.author / name).parent.mkdir(parents=True, exist_ok=True)
            (self.author / name).write_text('.build/\n__pycache__/\n' if name == '.gitignore' else 'license\n')
        (self.author / 'helper' / 'go.mod').write_text('module helper\n')
        git(self.author, 'add', '-A')
        git(self.author, 'commit', '-qm', 'packaging')
        git(self.author, 'push', '-q', 'origin', 'HEAD:main')
        git(self.clone, 'pull', '-q')
        # A stand-in toolchain: `go build` records its flags and writes the binary, `go list` names the module directory.
        tools, built = self.root / 'bin', self.root / 'go-build-args'
        tools.mkdir()
        (tools / 'go').write_text('#!/bin/sh\nif [ "$1" = list ]; then echo "%s"; exit 0; fi\necho "$@" >> "%s"\n'
                                  'while [ "$1" != -o ]; do shift; done\n: > "$2"\n' % (self.clone / 'relay' / 'tailscale-module', built))
        (tools / 'go').chmod(0o755)
        images = {part: f'example.test/{part}:1@sha256:{digit * 64}' for part, digit in (('server', 'a'), ('edge', 'b'), ('relay', 'c'), ('caddy', 'd'), ('server-ee', 'e'), ('console', 'f'), ('admin', '1'))}
        env = dict(ENV, PATH=f'{tools}{os.pathsep}{ENV["PATH"]}', PAPERBOAT_SELFHOST_ADDRESS_URL='https://api.example.test/selfhost/address',
                   PAPERBOAT_SELFHOST_IMAGES='\n'.join(f'{part} {image}' for part, image in images.items()), PAPERBOAT_SELFHOST_RELEASE_URL='https://releases.example.test/tuf',
                   PAPERBOAT_SELFHOST_DOCS_URL='https://docs.example.test/')
        output = self.clone / '.build' / 'selfhost'

        def package():
            return subprocess.run(['sh', str(self.clone / 'helper/deploy/package-selfhost.sh'), '2026.01.02.3', 'amd64', str(output)],
                                  env=env, capture_output=True, text=True)
        done = package()
        self.assertEqual(done.returncode, 0, done.stderr)
        self.assertIn('-X github.com/pinksaucepasta/paperboat/shared/buildinfo.Commit=' + git(self.clone, 'rev-parse', 'HEAD') + ' ', built.read_text())
        # The images are in the package itself, so the package's signature covers their content.
        listed = tarfile.open(output / 'paperboat-selfhost-linux-amd64.tar.gz').extractfile('images.json').read()
        self.assertEqual(json.loads(listed), {'version': '2026.01.02.3', 'images': images})
        shutil.rmtree(output)
        built.unlink()
        good = env['PAPERBOAT_SELFHOST_IMAGES']
        for bad in (good.replace('@sha256:' + 'a' * 64, ''), good.replace('a' * 64, 'a' * 63), good.replace('caddy ', 'proxy '), good + '\nserver example.test/other@sha256:' + 'e' * 64,
                    good.replace('example.test/edge', 'example.test/"edge')):
            env['PAPERBOAT_SELFHOST_IMAGES'] = bad
            self.assertEqual((package().returncode, built.exists(), output.exists()), (2, False, False), bad)
        env['PAPERBOAT_SELFHOST_IMAGES'] = good

        (self.clone / 'helper' / 'untracked.go').write_text('package main\n')
        done = package()
        self.assertEqual((done.returncode, built.exists(), output.exists()), (1, False, False))
        self.assertIn('uncommitted changes', done.stderr)

        self.commit(self.clone, 'helper/untracked.go')
        done = package()
        self.assertEqual((done.returncode, built.exists(), output.exists()), (1, False, False))
        self.assertIn('not on origin/main', done.stderr)


class ImageFilesTest(unittest.TestCase):
    def test_every_service_image_labels_and_stamps_the_commit_it_was_built_from(self):
        repo = Path(__file__).resolve().parents[2]
        for service in ('server', 'edge', 'relay'):
            text = (repo / service / 'deploy' / 'Dockerfile').read_text()
            build, runtime = text.split('AS runtime')
            self.assertIn('ARG PAPERBOAT_COMMIT\n', build.split('\nFROM ')[1], service)  # declared in the build stage
            self.assertIn('shared/buildinfo.Commit=${PAPERBOAT_COMMIT} ', build, service)
            self.assertIn('org.opencontainers.image.revision="${PAPERBOAT_COMMIT}"', runtime, service)
            self.assertIn('sh ../tools/release/check-image-args.sh', build, service)
            self.assertIn("\"${PAPERBOAT_COMMIT}\" | grep -Eq '^[0-9a-f]{40}$'", runtime, service)


if __name__ == '__main__':
    unittest.main()
