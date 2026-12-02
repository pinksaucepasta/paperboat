"""A test identity provider for SSO rows, started only while a console session of the SSO user is made.

No IdP runs anywhere. The smoke's fixture (~/.config/paperboat-dev/sso-fixture: realm.json with the users, the SAML client of the
WorkOS connection and the realm's signing key; tls.crt/tls.key whose CN is the IdP's host; fixture.json) is a Keycloak realm. A
session of one of its users is made by signing in through the IdP-initiated SAML URL of that client, which ends on the console's
signed-in pages, and is kept as a Playwright storage state (0600). When the saved state is missing or the console no longer
accepts it, `ensure_sso_state(t)` makes a fresh one:

  1. one linuxpool runner is claimed (holder text names "sso-idp fixture"), the three files are written to a 0700 directory on it
     through ssh stdin (never an argument), Keycloak runs there in Docker, TLS on the runner's port 8643 (the port the WorkOS connection's IdP URL names);
  2. the controller opens an ssh forward to that port; Chromium (console_session.mjs, headless, on the controller) maps the IdP's
     host to the forward and trusts only the IdP certificate's public key (--ignore-certificate-errors-spki-list);
  3. the IdP, its files and the forward are removed and the runner is freed, whatever happened.

Nothing of the fixture's files is printed or logged; the host name is read from the certificate, never typed here."""
import base64
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shlex
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import pool

FIXTURE_DIR = Path('~/.config/paperboat-dev/sso-fixture').expanduser()
DEFAULT_STATE = Path('~/.config/paperboat-dev/sso-alice.state').expanduser()
USER = 'alice'
IMAGE = 'quay.io/keycloak/keycloak:26.0'  # E2E_KEYCLOAK_IMAGE overrides
FILES = ('realm.json', 'tls.crt', 'tls.key')
HTTPS_PORT = 8643       # on the runner; the port the WorkOS connection's IdP SSO URL names
READY_BOUND = 240       # Keycloak's start with a realm import
SESSION_BOUND = 300     # console_session.mjs
LEASE_NEED = 1200
DOCKER = 'sudo -n docker'
ME = '/api/v1/me'


def state_path():
    return Path(config.setting('E2E_SSO_STATE', 'SMOKE_SSO_STATE', default=str(DEFAULT_STATE))).expanduser()


def sendable(cookie, host, now):
    """A saved cookie the console would be sent: its domain covers the host and it has not expired (session cookies: -1)."""
    domain = str(cookie.get('domain', '')).lstrip('.')
    expires = cookie.get('expires', -1)
    return bool(domain) and (host == domain or host.endswith('.' + domain)) and (expires in (-1, 0) or expires > now)


def valid(path, origin, opener=urllib.request.urlopen, now=None):
    """True when the console answers /api/v1/me 200 for the cookies of the saved state. Cookie values go only into the request."""
    try:
        cookies = json.loads(Path(path).read_text())['cookies']
    except (OSError, ValueError, KeyError, TypeError):
        return False
    host = urllib.parse.urlsplit(origin).hostname or ''
    sent = [f'{item["name"]}={item["value"]}' for item in cookies if sendable(item, host, now or time.time())]
    if not sent:
        return False
    request = urllib.request.Request(origin + ME, headers={'Cookie': '; '.join(sent), 'Accept': 'application/json',
                                                           'User-Agent': 'paperboat-golden-e2e'})
    try:
        with opener(request, timeout=30) as answer:
            return answer.status == 200
    except (urllib.error.URLError, OSError, ValueError):
        return False


def idp_host(certificate):
    """The IdP's host name: the CN of its certificate (read by openssl, nothing else of it)."""
    done = subprocess.run(['openssl', 'x509', '-in', str(certificate), '-noout', '-subject', '-nameopt', 'multiline'],
                          capture_output=True, text=True, timeout=30, check=False)
    for line in done.stdout.splitlines():
        if line.strip().startswith('commonName'):
            return line.split('=', 1)[1].strip()
    raise V.SetupError('the SSO fixture certificate has no common name')


def spki_hash(certificate):
    """base64 sha256 of the certificate's public key, the form Chromium's --ignore-certificate-errors-spki-list takes."""
    pubkey = subprocess.run(['openssl', 'x509', '-in', str(certificate), '-pubkey', '-noout'], capture_output=True,
                            timeout=30, check=False).stdout
    der = subprocess.run(['openssl', 'pkey', '-pubin', '-outform', 'der'], input=pubkey, capture_output=True, timeout=30,
                         check=False).stdout
    if not der:
        raise V.SetupError('the SSO fixture certificate has no readable public key')
    return base64.b64encode(hashlib.sha256(der).digest()).decode()


def idp_start(realm_file, host):
    """Keycloak's IdP-initiated SAML URL of the realm's SAML client: /realms/<realm>/protocol/saml/clients/<name>."""
    realm = json.loads(Path(realm_file).read_text())
    clients = [item for item in realm.get('clients', []) if item.get('protocol') == 'saml']
    names = [(item.get('attributes') or {}).get('saml_idp_initiated_sso_url_name') for item in clients]
    names = [name for name in names if name]
    if len(names) != 1 or not realm.get('realm'):
        raise V.SetupError('the SSO fixture realm needs exactly one SAML client with an IdP-initiated URL name')
    return f'https://{host}:{HTTPS_PORT}/realms/{realm["realm"]}/protocol/saml/clients/{names[0]}'


def keycloak_command(name, directory, image, host):
    """docker run of Keycloak with the realm imported and TLS from the fixture's own files. --user 0: the files sit in a 0700
    directory of the runner's user, which the image's default user could not read."""
    mounts = ' '.join(f'-v {shlex.quote(directory + "/" + file)}:{target}:ro' for file, target in (
        ('realm.json', '/opt/keycloak/data/import/realm.json'), ('tls.crt', '/etc/x509/tls.crt'), ('tls.key', '/etc/x509/tls.key')))
    options = ' '.join(['start-dev', '--import-realm', '--https-port=8443', '--https-certificate-file=/etc/x509/tls.crt',
                        '--https-certificate-key-file=/etc/x509/tls.key', f'--hostname=https://{host}:{HTTPS_PORT}', '--hostname-strict=true'])
    return (f'{DOCKER} run -d --name {shlex.quote(name)} --user 0 -p {HTTPS_PORT}:8443 {mounts} {shlex.quote(image)} {options}')


def free_port():
    with contextlib.closing(socket.socket()) as probe:
        probe.bind(('127.0.0.1', 0))
        return probe.getsockname()[1]


@contextlib.contextmanager
def forward(host, port, log):
    """ssh -L 127.0.0.1:<port> -> the runner's IdP port; closed on exit."""
    argv = ['ssh', *host.options, '-o', 'ExitOnForwardFailure=yes', '-N', '-L', f'127.0.0.1:{port}:127.0.0.1:{HTTPS_PORT}', host.alias]
    process = subprocess.Popen(argv, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE)
    try:
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            if process.poll() is not None:
                raise V.SetupError(f'the ssh forward to the IdP ended: {process.stderr.read().decode(errors="replace")[-300:]}')
            try:
                socket.create_connection(('127.0.0.1', port), timeout=2).close()
                break
            except OSError:
                time.sleep(1)
        else:
            raise V.SetupError('the ssh forward to the IdP never listened')
        yield
    finally:
        process.terminate()
        with contextlib.suppress(Exception):
            process.wait(10)
        log(f'ssh forward to the IdP closed (port {port})')


def claim_runner(t):
    purpose = f'sso-idp fixture {t.test.id} {t.tag}'

    def prepare(name):
        host = pool.golden_host(name)
        if not host.probe():
            raise V.SetupError('does not answer over ssh')
        pool.require_lease(host, name, LEASE_NEED, t.log)
        if host.run(f'{DOCKER} info --format {{{{.ServerVersion}}}}', timeout=90).code:
            raise V.SetupError('docker is not usable')
        return host
    return pool.claim_prepared(pool.POOLS[P.LINUX], LEASE_NEED, purpose, prepare, log=t.log, patience=t.runner_wait)


def make_session(t, out):
    """Make the SSO user's console session at `out` (0600). SetupError when any part of the way fails."""
    certificate = FIXTURE_DIR / 'tls.crt'
    for name in (*FILES, 'fixture.json'):
        if not (FIXTURE_DIR / name).is_file():
            raise V.SetupError(f'the SSO fixture is missing {name} in {FIXTURE_DIR}')
    try:  # Playwright's timeout errors echo the filled value (fill("...")): the node's stderr goes to the result, so register it first
        t.secret(json.loads((FIXTURE_DIR / 'fixture.json').read_text())['users'][USER])
    except (ValueError, KeyError, TypeError):
        raise V.SetupError(f'the SSO fixture has no password for {USER}') from None
    host_name = idp_host(certificate)
    start = idp_start(FIXTURE_DIR / 'realm.json', host_name)
    image = os.environ.get('E2E_KEYCLOAK_IMAGE') or IMAGE
    chromium = config.setting('E2E_PW_CHROMIUM', 'SMOKE_PW_CHROMIUM')
    module = os.environ.get('E2E_PW_MODULE') or config._targets().smoke_value('SMOKE_PW_MODULE') or ''
    claim, runner = claim_runner(t)
    name = f'g39idp-{t.tag}'
    directory = f'/tmp/{name}'
    try:
        t.log(f'sso-idp fixture on {claim.name}: {image}')
        runner.run(f'umask 077; rm -rf {shlex.quote(directory)}; mkdir -p {shlex.quote(directory)}', timeout=60)
        for file in FILES:
            done = runner.run(f'umask 077; cat > {shlex.quote(directory + "/" + file)}', timeout=60,
                              input=(FIXTURE_DIR / file).read_bytes())
            if done.code:
                raise V.SetupError(f'could not copy {file} to {claim.name}')
        started = runner.run(keycloak_command(name, directory, image, host_name), timeout=600)
        if started.code:
            raise V.SetupError(f'Keycloak did not start on {claim.name}: {t.redact(started.output)[-300:]}')
        ready = runner.run(f'for i in $(seq {READY_BOUND // 3}); do curl -sk -o /dev/null -w %{{http_code}} '
                           f'https://127.0.0.1:{HTTPS_PORT}/realms/ 2>/dev/null | grep -q "^[234]" && exit 0; sleep 3; done; '
                           f'{DOCKER} logs --tail 8 {shlex.quote(name)} 2>&1; exit 1', timeout=READY_BOUND + 60)
        if ready.code:
            raise V.SetupError(f'Keycloak was not ready on {claim.name}: {t.redact(ready.output)[-400:]}')
        port = free_port()
        t.log(f'sso-idp fixture: forward 127.0.0.1:{port} -> {claim.name}:{HTTPS_PORT}')
        with forward(runner, port, t.log):
            environment = {**os.environ, 'ORIGIN': config.console_origin(), 'PW_CHROMIUM': chromium, 'IDP_START': start,
                           'CHROMIUM_ARGS': json.dumps([f'--host-resolver-rules=MAP {host_name} 127.0.0.1:{port}',
                                                        f'--ignore-certificate-errors-spki-list={spki_hash(certificate)}'])}
            if module:
                environment['PW_MODULE'] = module
            temporary = f'{out}.new'
            done = subprocess.run(['node', str(config.DEVICE_SMOKE / 'console_session.mjs'), 'sso', USER,
                                   str(FIXTURE_DIR / 'fixture.json'), temporary], capture_output=True, text=True,
                                  timeout=SESSION_BOUND, env=environment, stdin=subprocess.DEVNULL, check=False, umask=0o077)
            if done.returncode:
                Path(temporary).unlink(missing_ok=True)
                raise V.SetupError(f'the SSO user\'s console session was not made (exit {done.returncode}): '
                                   f'{t.redact(done.stderr)[-300:]}')
            os.replace(temporary, out)
            os.chmod(out, 0o600)
    finally:
        with contextlib.suppress(Exception):
            runner.run(f'{DOCKER} rm -f {shlex.quote(name)} >/dev/null 2>&1; rm -rf {shlex.quote(directory)}', timeout=120)
        pool.free_quietly(claim, t.log)
    return out


def ensure_sso_state(t):
    """A valid console session of the SSO user: the saved one, or a fresh one made now. One cell makes it at a time."""
    path = state_path()
    origin = config.console_origin()
    if valid(path, origin):
        return path
    path.parent.mkdir(parents=True, exist_ok=True)
    with open(f'{path}.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if valid(path, origin):  # another cell made it while this one waited
            return path
        with t.setup('make the SSO user\'s console session through a test IdP'):
            make_session(t, str(path))
    t.note('sso_state', 'made fresh')
    return path
