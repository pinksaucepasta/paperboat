#!/usr/bin/env python3
"""Build all launch device artifacts once from an isolated committed revision.

build_devices.py --server-url CONFIGURED_API_URL --output .build [--revision HEAD] [--sentry-dsn-file PATH]
Custom test builds deliberately have no release URL and cannot auto-update.
Every test build reports to the test error tracker: the DSN is read from a file on the building host
(--sentry-dsn-file, else PB_DEV_SENTRY_DSN_FILE, else ~/.config/paperboat-dev/glitchtip-dsn-go) and the build
fails without it. The value is never printed and is not written to the manifest.
The manifest appears only after all three binaries and compressed archives succeed.
"""
import argparse
import urllib.parse
import hashlib
import json
import lzma
import os
from pathlib import Path
import re
import shutil
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]


def git(*args):
    return subprocess.check_output(['git', '-C', str(ROOT), *args], text=True).strip()


def api_url(value):
    parsed = urllib.parse.urlsplit(value.strip())
    host = (parsed.hostname or '').lower()
    if parsed.scheme != 'https' or not host or '@' in parsed.netloc or parsed.path not in ('', '/') or parsed.query or parsed.fragment:
        raise argparse.ArgumentTypeError('--server-url must be the https Paperboat API URL')
    if host.startswith(('app.', 'console.')):
        raise argparse.ArgumentTypeError('--server-url must be the API, not the console host ' + host)
    return parsed.scheme + '://' + parsed.netloc


def sentry_dsn(path):
    try:
        value = Path(path).expanduser().read_text().strip()
    except (OSError, UnicodeError):
        raise RuntimeError('the error tracker DSN file ' + str(path) + ' cannot be read: not building') from None
    # no spaces or quotes: the value goes into one -X flag
    if not re.fullmatch(r'https://[^@\s\'"]+@[^@\s\'"]+', value):
        raise RuntimeError('the file ' + str(path) + ' does not hold a DSN: not building')
    return value


def tray_build(cli, platform, architecture, env):
    """The menu bar app rides inside pb (internal/traybin, -tags traybundle), as in tools/build-release-asset.sh."""
    flags = '-s -w'
    if platform == 'windows':
        flags += ' -H=windowsgui'
        resource = cli / 'cmd' / 'pb-tray' / ('winres_windows_' + architecture + '.syso')
        if subprocess.run(['go', 'run', './tools/mkwinres', '-tray', '-arch', architecture, '-out', str(resource)],
                          cwd=cli).returncode != 0:
            raise RuntimeError('go run ./tools/mkwinres -tray failed for ' + platform + '/' + architecture)
    if subprocess.run(['go', 'build', '-trimpath', '-ldflags', flags, '-o', 'internal/traybin/pb-tray', './cmd/pb-tray'],
                      cwd=cli, env=env).returncode != 0:
        raise RuntimeError('go build failed for pb-tray ' + platform + '/' + architecture)


def build(args):
    dsn = sentry_dsn(args.sentry_dsn_file)
    commit = git('rev-parse', args.revision + '^{commit}')
    version = 'dev-' + git('rev-parse', '--short', commit)
    destination = args.output.resolve() / version
    destination.mkdir(parents=True, exist_ok=True)
    manifest = destination / 'manifest.json'
    if manifest.exists():
        raise RuntimeError('committed build already exists; use its manifest instead of rebuilding')
    values = dict(Version=version, Commit=commit, ProtocolVersion='1',
                  DefaultServerURL=args.server_url, DefaultReleaseURL='',
                  DefaultSentryDSN=dsn, DefaultSentryRelease='paperboat:' + version,
                  DefaultSentryEnvironment='dev')
    flags = ' '.join('-X github.com/pinksaucepasta/paperboat/cli/internal/buildinfo.' + key + '=' + value
                     for key, value in values.items())
    with tempfile.TemporaryDirectory(prefix='paperboat-device-source-') as directory:
        source = Path(directory) / 'source'
        subprocess.run(['git', '-C', str(ROOT), 'worktree', 'add', '--detach', str(source), commit],
                       check=True, stdout=subprocess.DEVNULL)
        artifacts = {}
        try:
            for platform, architecture in [('linux', 'amd64'), ('linux', 'arm64'), ('darwin', 'arm64'), ('windows', 'amd64')]:
                name = 'pb-' + platform + '-' + architecture + ('.exe' if platform == 'windows' else '')
                binary = destination / name
                env = dict(os.environ, CGO_ENABLED='0', GOOS=platform, GOARCH=architecture)
                tray_build(source / 'cli', platform, architecture, env)
                result = subprocess.run(['go', 'build', '-trimpath', '-tags', 'traybundle', '-ldflags', flags, '-o', str(binary),
                                         './cmd/pb'], cwd=source / 'cli', env=env)
                if result.returncode != 0:  # not check=True: its error repeats the arguments, DSN included
                    raise RuntimeError('go build failed for ' + name + ' (exit ' + str(result.returncode) + ')')
                data = binary.read_bytes()
                if dsn.encode() not in data or ('paperboat:' + version).encode() not in data:
                    raise RuntimeError(name + ' was built without the error tracker DSN or release name')
                with binary.open('rb') as raw, lzma.open(str(binary) + '.xz', 'wb', preset=3) as compressed:
                    shutil.copyfileobj(raw, compressed)
                artifacts[name] = dict(sha256=hashlib.sha256(binary.read_bytes()).hexdigest(),
                                       bytes=binary.stat().st_size)
                print(version, name, 'PASS', flush=True)
            temporary = destination / 'manifest.pending'
            temporary.write_text(json.dumps(dict(commit=commit, version=version, artifacts=artifacts)))
            temporary.replace(manifest)
        finally:
            subprocess.run(['git', '-C', str(ROOT), 'worktree', 'remove', '--force', str(source)], check=True)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--revision', default='HEAD')
    parser.add_argument('--server-url', required=True, type=api_url)
    parser.add_argument('--output', type=Path, required=True)
    parser.add_argument('--sentry-dsn-file', default=os.environ.get('PB_DEV_SENTRY_DSN_FILE')
                        or '~/.config/paperboat-dev/glitchtip-dsn-go')
    build(parser.parse_args())
