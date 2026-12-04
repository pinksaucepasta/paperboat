#!/usr/bin/env python3
"""Replace the managed API only after readiness; retain live old connections."""
import argparse
import fcntl
import json
import os
from pathlib import Path
import re
import subprocess
import time
import urllib.parse

# Logs of retired server containers are kept this long under rollout-logs/.
LOG_RETENTION_SECONDS = 7 * 24 * 3600
# Server images kept besides the deployed one (rollback targets); older ones and all build cache are
# removed after each rollout. Unbounded, they filled the disk once (96 images and 50 GB of build
# cache, 99% full, 2026-10-23). An age filter (24 h) still let one evening's builds grow 22 GB, and
# on the containerd image store (Docker 29) size bounds (--keep-storage, --max-used-space) free
# nothing, so the whole cache goes: the next build re-downloads Go modules (about a minute).
PREVIOUS_IMAGES_KEPT = 2
# The server's logs must outlive its container and cover a week: compose.yaml's rotated json files held about 3 hours
# (2026-11-30). The rule of the edge and relay containers (helper/internal/containers/logdriver.go): journald when the
# daemon has the driver and the host keeps a persistent journal, else those json files (50m x 5). A rollout never fails
# over logging. The server also waits for the host's one-time deploy/setup-server-journal.sh: without it the journal
# holds little, and rsyslog would write the server's lines a second time into /var/log/syslog until the disk filled.
JOURNAL_SETUP = '/etc/systemd/journald.conf.d/50-paperboat-server.conf'  # written last by that script
JOURNAL_SOCKET = '/run/systemd/journal/socket'
JOURNAL_DIRECTORY = '/var/log/journal'  # without it the journal is in memory and lost on reboot
JOURNAL_OVERRIDE = 'compose.journald.yaml'  # written by each rollout that uses it (JSON is YAML)
JOURNAL_LOGGING = {'services': {'server': {'logging': {'driver': 'journald', 'options': {'tag': 'paperboat-server'}}}}}


# The release canary (deploy/release.py): one container beside the serving one, on the same database, served alone at
# PAPERBOAT_CANARY_API_HOST and given a share of API traffic through canary-route.caddy, which the Caddyfile imports into
# the API upstream. Sticky per client by Caddy's cookie policy, so a browser stays on one version; a new client is
# placed by weight. https://caddyserver.com/docs/caddyfile/directives/reverse_proxy#load-balancing
CANARY = 'paperboat-server-canary'
CANARY_ROUTE = 'canary-route.caddy'
CANARY_COOKIE = 'pb_server'


def canary_route(weight):
    """canary-route.caddy for a canary share of `weight` percent of new API clients (0: no canary upstream)."""
    if not 0 <= weight <= 50:
        raise RolloutError('Canary weight is a percentage from 0 to 50.')
    if weight == 0:
        return '# canary off: every API request goes to the serving server\n'
    return (f'to {CANARY}:8080\n'
            f'lb_policy cookie {CANARY_COOKIE} {{\n\tfallback weighted_round_robin {100 - weight} {weight}\n}}\n')


def journal_on_host():
    return Path(JOURNAL_SOCKET).is_socket() and Path(JOURNAL_DIRECTORY).is_dir()


class RolloutError(Exception):
    pass


class PostDeployFailed(RolloutError):
    """The new server serves, but a post-deploy migration failed (exit 4): never rolled back, fixed forward."""


class SchemaSkewRefused(RolloutError):
    """A rollback across applied migrations without a passing schema-skew check (exit 3)."""


# Applied goose version; the schema a deploy migrated from is kept in the state so a rollback can see it. The database
# runs on its own host: the host's psql reaches it with the server's DSN, passed as libpq variables (never in argv).
SCHEMA = ['psql', '-X', '-tAc', 'select max(version_id) from paperboat.goose_db_version']


def database_env(server_env):
    """libpq variables of PAPERBOAT_DATABASE_DSN (a postgres:// URL) in server.env's text."""
    match = re.search(r'^PAPERBOAT_DATABASE_DSN=(.*)$', server_env, flags=re.M)
    value = match.group(1).strip().strip('\'"') if match else ''
    refused = RolloutError('server.env needs PAPERBOAT_DATABASE_DSN as a postgres:// URL with a host (percent-encode '
                           'reserved characters in the password); the schema version cannot be read. Nothing was changed.')
    try:
        dsn = urllib.parse.urlsplit(value)
        port = dsn.port
    except ValueError:
        raise refused from None
    if dsn.scheme not in ('postgres', 'postgresql') or not dsn.hostname or dsn.fragment:
        raise refused
    env = {'PGHOST': dsn.hostname, 'PGPORT': str(port or 5432), 'PGUSER': urllib.parse.unquote(dsn.username or ''),
           'PGDATABASE': urllib.parse.unquote(dsn.path.lstrip('/')), 'PGCONNECT_TIMEOUT': '10'}
    if dsn.password is not None:
        env['PGPASSWORD'] = urllib.parse.unquote(dsn.password)
    names = {'sslmode': 'PGSSLMODE', 'sslrootcert': 'PGSSLROOTCERT', 'sslcert': 'PGSSLCERT', 'sslkey': 'PGSSLKEY'}
    for key, val in urllib.parse.parse_qsl(dsn.query):
        if key in names:
            env[names[key]] = val
    return {k: v for k, v in env.items() if v}


def connection_count(contents):
    """Count accepted live TCP sockets on this process namespace's listen ports."""
    rows = [line.split() for content in contents for line in content.splitlines()[1:]]
    ports = {row[1].rsplit(':', 1)[1] for row in rows if len(row) > 3 and row[3] == '0A'}
    return sum(len(row) > 3 and row[1].rsplit(':', 1)[1] in ports
               and row[3] not in ('0A', '06', '07') for row in rows)


class Rollout:
    def __init__(self, directory):
        self.root = Path(directory)
        self.state_path = self.root / 'server-rollout.json'
        self.journal = self.root / 'server-rollout-pending.json'
        self.log = (self.root / 'server-rollout.log').open('ab')

    def run(self, args, image=None, timeout=120, extra_env=None):
        env = dict(os.environ, **(extra_env or {}))
        if image:
            env['PAPERBOAT_SERVER_IMAGE'] = image
        result = subprocess.run(args, cwd=self.root, env=env, stdout=subprocess.PIPE,
                                stderr=self.log, timeout=timeout)
        if result.returncode:
            self.log.write(result.stdout)
            self.log.flush()
            raise RolloutError('Deployment step failed: ' + ' '.join(args[:3])
                               + '. Inspect the protected server-rollout.log.')
        return result.stdout

    def save(self, path, value):
        temporary = path.with_suffix('.next')
        temporary.write_text(json.dumps(value) + '\n')
        temporary.replace(path)

    def current(self):
        if self.state_path.exists():
            return json.loads(self.state_path.read_text())
        container = self.run(['docker', 'compose', 'ps', '-q', 'server']).decode().strip()
        if not container:
            raise RolloutError('No running initial server. Bootstrap Compose first.')
        info = json.loads(self.run(['docker', 'inspect', container]))[0]
        return {'active': info['Name'].lstrip('/'), 'retired': []}

    def ready(self, name):
        # The container needs a database and provider configuration, not just a
        # bound socket. Do not log response bodies or resolved environment.
        try:
            self.run(['docker', 'exec', name, 'curl', '-fsS', '--max-time', '3',
                      'http://127.0.0.1:8080/readyz'], timeout=5)
            return True
        except (RolloutError, subprocess.TimeoutExpired):
            return False

    def server_compose_files(self):
        """The -f options that start the server: with journald, an override that sends its logs to the host journal."""
        if not Path(JOURNAL_SETUP).is_file():
            print('Warning: the server logs to rotated json files (hours of history, lost with the container). '
                  'Run setup-server-journal.sh on this host (deploy/README.md), then roll out again.')
            return []
        try:
            if not journal_on_host() or b'"journald"' not in self.run(
                    ['docker', 'info', '--format', '{{json .Plugins.Log}}'], timeout=30):
                return []
        except (OSError, RolloutError, subprocess.TimeoutExpired):
            return []
        self.save(self.root / JOURNAL_OVERRIDE, JOURNAL_LOGGING)
        return ['-f', 'compose.yaml', '-f', JOURNAL_OVERRIDE]

    def reload(self):
        self.run(['docker', 'compose', 'exec', '-T', 'proxy', 'caddy', 'reload',
                  '--config', '/etc/caddy/Caddyfile'], timeout=30)

    def reap(self, state):
        retained = []
        for name in state['retired']:
            # Read-only kernel state includes HTTP/2, long responses, and control
            # streams. A retirement deadline must never kill an admitted stream.
            info = json.loads(self.run(['docker', 'inspect', name]))[0]
            if info['State']['Running']:
                sockets = [self.run(['docker', 'exec', name, 'cat', path]).decode()
                           for path in ('/proc/net/tcp', '/proc/net/tcp6')]
                if connection_count(sockets):
                    retained.append(name)
                    continue
                self.run(['docker', 'stop', '--time', '30', name], timeout=40)
            driver = ((info.get('HostConfig') or {}).get('LogConfig') or {}).get('Type')
            self.keep_logs(name, journaled=driver == 'journald')
            self.run(['docker', 'rm', name])
        state['retired'] = retained
        self.save(self.state_path, state)
        return len(retained)

    def keep_logs(self, name, journaled=False):
        # A request answered by a draining server must stay traceable after the
        # container is removed. The host journal already keeps a journald
        # container's lines, and copying them out (`docker logs` reads the whole
        # journal history) would be unbounded. Best effort: a failed copy never
        # blocks retirement.
        logs = self.root / 'rollout-logs'
        try:
            logs.mkdir(mode=0o700, exist_ok=True)
            cutoff = time.time() - LOG_RETENTION_SECONDS
            for old in logs.glob('*.log'):
                if old.stat().st_mtime < cutoff:
                    old.unlink()
            if journaled:
                return
            with open(logs / (name + '.log'), 'wb', opener=lambda p, f: os.open(p, f, 0o600)) as out:
                subprocess.run(['docker', 'logs', name], cwd=self.root, stdout=out,
                               stderr=subprocess.STDOUT, timeout=120)
        except (OSError, subprocess.SubprocessError) as error:
            self.log.write(('Could not keep logs of %s: %s\n' % (name, error)).encode())
            self.log.flush()

    def prune_images(self, deployed):
        # Best effort: a failed prune never fails a rollout that is already serving.
        try:
            used = set(self.run(['docker', 'ps', '-a', '--format', '{{.Image}}']).decode().split())
            rows = self.run(['docker', 'image', 'ls', 'paperboat-server', '--format',
                             '{{.Repository}}:{{.Tag}} {{.CreatedAt}}']).decode().splitlines()
            images = [row.split(' ', 1) for row in rows if ' ' in row]
            images = [row for row in images if not row[0].endswith(':<none>')]
            images.sort(key=lambda row: row[1], reverse=True)
            kept = 0
            for name, _ in images:
                if name == deployed or name in used:
                    continue
                if kept < PREVIOUS_IMAGES_KEPT:
                    kept += 1
                    continue
                self.run(['docker', 'rmi', name])
            self.run(['docker', 'image', 'prune', '-f'])
            self.run(['docker', 'builder', 'prune', '-af'], timeout=600)
        except (RolloutError, subprocess.SubprocessError) as error:
            self.log.write(('Could not prune images: %s\n' % error).encode())
            self.log.flush()

    def recover(self):
        if not self.journal.exists():
            return
        record = json.loads(self.journal.read_text())
        old = record['before']
        # Restoring the old route is a rollback: across migrations it needs the same proof (nothing changed here).
        if record.get('migrated'):
            raise SchemaSkewRefused('Interrupted rollout after migrations: the route was not restored to the previous '
                                    'server, which has no proof it works on the new schema. Finish the switch to '
                                    f"{record['candidate']} by hand (Caddyfile, .env, server-rollout.json) or roll forward.")
        if not self.ready(old['active']):
            raise RolloutError('Interrupted rollout: previous server is not ready;'
                               ' retain both containers and inspect the protected journal.')
        # On interruption restore routing before touching either process. A new
        # server may already hold live streams, so retain it until they finish.
        (self.root / 'Caddyfile').write_text(record['caddy'])
        self.reload()
        (self.root / '.env').write_text(record['env'])
        old['retired'].append(record['candidate'])
        self.save(self.state_path, old)
        self.journal.unlink()

    def migrate(self, image, pre_deploy):
        """Apply migrations with the image; pre_deploy stops before the first post-deploy migration (migration_check.py)."""
        command = ['paperboat-server', 'migrate'] + (['--pre-deploy'] if pre_deploy else [])
        self.run(['docker', 'compose', 'run', '--rm', '--no-deps', 'migrate', *command], image=image, timeout=300)

    def checked_image(self, image, commit):
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._/@:-]{0,511}", image):
            raise RolloutError("Use one valid Docker image reference.")
        info = json.loads(self.run(['docker', 'image', 'inspect', image]))[0]
        revision = ((info.get('Config') or {}).get('Labels') or {}).get('org.opencontainers.image.revision', '')
        if revision != commit:
            raise RolloutError(f'Image {image} was built from {revision or "an unknown commit"}, not {commit or "the commit "
                               'to deploy (--commit)'}. Build it again under a new tag; nothing was changed.')
        return info

    def route_canary(self, weight):
        route, path = canary_route(weight), self.root / CANARY_ROUTE
        if path.exists() and path.read_text() == route:
            return f'Canary share of new API clients: {weight}% (unchanged).'
        # In place: the proxy bind-mounts the file's inode (as the Caddyfile).
        path.write_text(route)
        self.reload()
        return f'Canary share of new API clients: {weight}%.'

    def canary(self, image, commit):
        """Replace the canary container with one on `image`, after its pre-deploy migrations; it takes no API share."""
        self.recover()
        self.checked_image(image, commit)
        database_env((self.root / 'server.env').read_text())
        self.route_canary(0)
        self.migrate(image, pre_deploy=True)
        self.stop_canary()
        self.run(['docker', 'compose', *self.server_compose_files(), 'run', '-d', '--no-deps', '--name', CANARY, 'server'],
                 image=image)
        for _ in range(60):
            if self.ready(CANARY):
                break
            time.sleep(1)
        else:
            self.run(['docker', 'stop', '--time', '30', CANARY], timeout=40)
            raise RolloutError(f'Canary {image} did not become ready; it was left stopped for its logs '
                               f'(docker logs {CANARY}). The serving server was not touched.')
        self.run(['docker', 'update', '--restart', 'unless-stopped', CANARY])
        return f'Canary {image} is ready at the canary host; it takes no API share yet.'

    def stop_canary(self):
        """Take the canary out of the API route and remove its container (its logs are kept as a retired server's)."""
        # Always written and reloaded: after a failed reload the file can say "off" while Caddy still routes a share.
        (self.root / CANARY_ROUTE).write_text(canary_route(0))
        self.reload()
        if self.run(['docker', 'container', 'ls', '-a', '--filter', f'name=^/{CANARY}$', '--format', '{{.Names}}']).strip():
            self.run(['docker', 'stop', '--time', '30', CANARY], timeout=40)
            self.keep_logs(CANARY)
            self.run(['docker', 'rm', CANARY])
        return 'Canary stopped; every API request goes to the serving server.'

    def schema(self):
        return int(self.run(SCHEMA, timeout=30, extra_env=database_env((self.root / 'server.env').read_text())).strip() or 0)

    def deploy(self, image, rollback=False, commit='', schema_skew_ok=False):
        if not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9._/@:-]{0,511}", image):
            raise RolloutError("Use one valid Docker image reference.")
        self.recover()
        before = self.current()
        # The limit keeps forward deploys from piling up processes; a rollback restores service, so it never waits
        # (2026-11-12 19:59Z: the gate's rollback of .13.4 was refused here and prod stayed on the failed build).
        # Two retained + active + a rollback is db.RolloutInstances (4): change both together, the database pools are sized from it.
        # Migration downs are not rollbacks: after migrations the previous server runs on the new schema, which only
        # tools/device-smoke/skew_check.sh's schema stage proves (2026-11-21: .917 rolled back onto 490, 503s).
        if rollback and 'migrated_from' in before and not schema_skew_ok:
            raise SchemaSkewRefused(
                f"Refused to roll back: the serving server's deploy migrated the schema from {before['migrated_from']} "
                f"to {before.get('schema')} and no passing schema-skew check proves the previous server works on it. "
                'The current server keeps serving; fix forward with a new build. Nothing was changed.')
        if self.reap(before) >= 2 and not rollback:
            raise RolloutError('Two previous servers still hold live connections. '
                               'Run --reap after those sessions finish; none were stopped.')
        database_env((self.root / 'server.env').read_text())  # refuse a bad DSN before migrations run
        info = json.loads(self.run(['docker', 'image', 'inspect', image]))[0]
        # A tag can name an older build than the one just built (2026-11-19: .9 was rehearsed from the commit before
        # it). A forward deploy ships only the image built from the commit it was told to ship; a rollback restores a
        # noted image whose commit is not known here.
        revision = ((info.get('Config') or {}).get('Labels') or {}).get('org.opencontainers.image.revision', '')
        if not rollback and revision != commit:
            raise RolloutError(f'Image {image} was built from {revision or "an unknown commit"}, not {commit or "the commit "
                               'to deploy (--commit)'}. Build it again under a new tag; nothing was changed.')
        active = json.loads(self.run(['docker', 'inspect', before['active']]))[0]
        if active['Image'] == info['Id']:
            return 'Current server already runs this image.'
        # Migrations run while the current version is still serving (additive: the previous server keeps working on them).
        # The active server's recorded schema, so a retry after a failed rollout (migrations done, candidate never
        # ready) still sees the boundary; the database is read only before the first recorded deploy.
        schema_before = before['schema'] if 'schema' in before else self.schema()
        # Post-deploy migrations (a dropped column the previous server still reads) wait until it no longer serves.
        self.migrate(image, pre_deploy=True)
        schema = self.schema()
        # The name follows the image id, so rolling back to the image of a server that is still draining (it holds live
        # connections and cannot be removed) meets its name: take the next free one (2026-11-12, the rollback of .12.1 failed on this).
        base = 'paperboat-server-' + info['Id'].split(':')[-1][:16]
        candidate = base
        for attempt in range(2, 12):
            if not self.run(['docker', 'container', 'ls', '-a', '--filter', 'name=^/' + candidate + '$', '--format', '{{.Names}}']).strip():
                break
            candidate = f'{base}-r{attempt}'
        else:
            raise RolloutError('Replacement container names are all taken; run --reap after the draining sessions finish. Nothing was removed.')
        try:
            self.run(['docker', 'compose', *self.server_compose_files(), 'run', '-d', '--no-deps', '--name', candidate,
                      'server'], image=image)
            for _ in range(60):
                if self.ready(candidate):
                    break
                time.sleep(1)
            else:
                raise RolloutError('Replacement server did not become ready; previous server retained.')
            self.run(['docker', 'update', '--restart', 'unless-stopped', candidate])
            caddy = (self.root / 'Caddyfile').read_text()
            env = (self.root / '.env').read_text()
            updated, count = re.subn(r'reverse_proxy (?:server|'
                                    + re.escape(before['active']) + r'):8080\b',
                                    'reverse_proxy ' + candidate + ':8080', caddy)
            if count != 2:
                raise RolloutError('Expected API and installer upstreams; routing was not changed.')
            next_env, count = re.subn(r'^PAPERBOAT_SERVER_IMAGE=.*$',
                                     'PAPERBOAT_SERVER_IMAGE=' + image, env, flags=re.M)
            if count != 1:
                raise RolloutError('Expected one managed server image setting; routing was not changed.')
            self.save(self.journal, {'before': before, 'candidate': candidate, 'migrated': schema != schema_before,
                                     'caddy': caddy, 'env': env})
            # Preserve the bind-mounted inode. Replacing the host file would leave
            # the proxy reading its previous inode during reload.
            (self.root / 'Caddyfile').write_text(updated)
            self.reload()
            (self.root / '.env').write_text(next_env)
            state = {'active': candidate, 'retired': before['retired'] + [before['active']], 'schema': schema}
            if schema != schema_before:
                state['migrated_from'] = schema_before
            self.save(self.state_path, state)
            self.journal.unlink()
        except BaseException:
            if self.journal.exists():
                self.recover()
            else:
                # A pre-routing candidate cannot hold admitted user traffic.
                self.run(['docker', 'rm', '-f', candidate])
            raise
        # Traffic has moved: the retired server stops its background workers and hands worker
        # leadership to the replacement; it keeps serving the connections it holds (F21-04).
        # Outside the rollback path on purpose: a failed signal must never remove the new server.
        try:
            self.run(['docker', 'kill', '--signal=SIGUSR1', before['active']])
        except RolloutError as error:
            print('Warning: retired server was not told to drain its workers:', error)
        # Post-deploy migrations run once the new server serves every new request. A failure keeps it serving: fix forward.
        try:
            self.migrate(image, pre_deploy=False)
            schema_after = self.schema()
        except (RolloutError, subprocess.SubprocessError, ValueError) as error:
            raise PostDeployFailed(f'The new server is serving, but its post-deploy migrations failed: {error} '
                                   'Fix forward with a new migration; nothing was rolled back.') from None
        if schema_after != schema:
            state['schema'] = schema_after
            state.setdefault('migrated_from', schema_before)
            self.save(self.state_path, state)
        retained = self.reap(state)
        self.prune_images(image)
        return 'Ready replacement is serving; retained draining servers: ' + str(retained)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--directory', default='/opt/paperboat')
    parser.add_argument('--image')
    parser.add_argument('--commit', default='', help='the commit the image must have been built from (its revision label)')
    parser.add_argument('--reap', action='store_true')
    parser.add_argument('--rollback', action='store_true', help='with --image: deploy even while two servers drain')
    parser.add_argument('--canary', action='store_true', help='with --image and --commit: replace the canary container')
    parser.add_argument('--canary-weight', type=int, help='percent of new API clients sent to the canary (0 to 50)')
    parser.add_argument('--canary-stop', action='store_true', help='take the canary out of routing and remove it')
    parser.add_argument('--schema-skew-ok', action='store_true',
                        help='with --rollback: the schema-skew check passed for this pair, so roll back across migrations')
    args = parser.parse_args()
    if args.canary_weight is not None or args.canary_stop:
        if args.image or args.reap or args.canary:
            parser.error('--canary-weight and --canary-stop take no other action')
    elif bool(args.image) == args.reap:
        parser.error('choose --image or --reap')
    if args.canary and (args.rollback or not args.image):
        parser.error('--canary needs --image and --commit')
    if args.image and not args.rollback and not args.commit:
        parser.error('--image needs --commit <sha> (the image must carry that revision), or --rollback')
    os.umask(0o077)
    root = Path(args.directory)
    with (root / 'server-rollout.lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        rollout = Rollout(root)
        try:
            if args.canary_stop:
                print(rollout.stop_canary())
            elif args.canary_weight is not None:
                print(rollout.route_canary(args.canary_weight))
            elif args.canary:
                print(rollout.canary(args.image, args.commit))
            elif args.reap:
                rollout.recover()
                print('Draining servers retained:', rollout.reap(rollout.current()))
            else:
                print(rollout.deploy(args.image, args.rollback, args.commit, args.schema_skew_ok))
        finally:
            rollout.log.close()


if __name__ == '__main__':
    try:
        main()
    except SchemaSkewRefused as error:
        print(str(error))
        raise SystemExit(3)
    except PostDeployFailed as error:
        print(str(error))
        raise SystemExit(4)
    except (RolloutError, subprocess.TimeoutExpired, BlockingIOError) as error:
        print(str(error))
        raise SystemExit(1)
