"""A test identity provider for SSO rows, started only while a console session of the SSO user is made.

No IdP runs anywhere. The smoke's fixture (~/.config/paperboat-dev/sso-fixture: realm.json with the users, the SAML client of the
WorkOS connection and the realm's signing key; tls.crt/tls.key whose CN is the IdP's host; fixture.json) is a Keycloak realm. A
session of one of its users is made by signing in through the IdP-initiated SAML URL of that client, which ends on the console's
signed-in pages, and is kept as a Playwright storage state (0600). When the saved state is missing or the console no longer
accepts it, `ensure_sso_state(t)` makes a fresh one:

  1. one linuxpool runner is claimed (holder text names "sso-idp fixture"), the three files are written to a 0700 directory on it
     through ssh stdin (never an argument), Keycloak runs there in Docker, TLS on the runner's port 8643 (the port the WorkOS connection's IdP URL names);
  2. on that same runner, never on the controller: console_session.mjs runs in headless Chromium (the pinned Playwright of
     fixtures/browser.py), maps the IdP's host to 127.0.0.1 and trusts only the IdP certificate's public key
     (--ignore-certificate-errors-spki-list); the password file reaches it over ssh stdin; the storage state comes back over
     the ssh stdout pipe and is written here, mode 0600;
  3. the IdP and the files are removed and the runner is freed, whatever happened.

Nothing of the fixture's files is printed or logged; the host name is read from the certificate, never typed here."""
import base64
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import shlex
import subprocess
import time
import urllib.error
import urllib.parse
import urllib.request

from e2e.core import config, platforms as P, verdict as V
from e2e.fixtures import browser, pool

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


def session_command(directory, host, start, certificate):
    """The browser step on the runner: console_session.mjs in the 0700 directory. The state goes to stdout, a failure's tail to
    stderr; nothing here is secret (the password is in fixture.json there)."""
    arguments = json.dumps([f'--host-resolver-rules=MAP {host} 127.0.0.1:{HTTPS_PORT}',
                            f'--ignore-certificate-errors-spki-list={spki_hash(certificate)}'])
    return (f'umask 077; cd {shlex.quote(directory)} && export ORIGIN={shlex.quote(config.console_origin())} '
            f'IDP_START={shlex.quote(start)} CHROMIUM_ARGS={shlex.quote(arguments)} '
            f'PW_MODULE={browser.PW_DIR}/node_modules/playwright/index.mjs && '  # $HOME is the runner's
            f'timeout -k 10 {SESSION_BOUND} node console_session.mjs sso {shlex.quote(USER)} fixture.json state.json >/dev/null 2>err.txt'
            f' || {{ code=$?; tail -c 600 err.txt >&2; exit $code; }}; cat state.json')


def save_state(text, out):
    """The state the runner sent, checked to be a storage state and written to `out` (0600). Never echoed on a failure."""
    try:
        cookies = json.loads(text)['cookies']
    except (ValueError, KeyError, TypeError):
        raise V.SetupError('the browser on the runner sent no storage state') from None
    if not isinstance(cookies, list) or not cookies:
        raise V.SetupError('the browser on the runner sent a storage state without cookies')
    descriptor = os.open(out, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(descriptor, 'w') as handle:
        handle.write(text)
    os.chmod(out, 0o600)


def stage(runner, claim, directory, sources):
    """The files of `sources` ({name: local path}) into the runner's 0700 directory over stdin (never an argument)."""
    for file, source in sources.items():
        done = runner.run(f'umask 077; cat > {shlex.quote(directory + "/" + file)}', timeout=60, input=source.read_bytes())
        if done.code:
            raise V.SetupError(f'could not copy {file} to {claim.name}')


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
    sources = {file: FIXTURE_DIR / file for file in (*FILES, 'fixture.json')}
    sources['console_session.mjs'] = config.DEVICE_SMOKE / 'console_session.mjs'
    claim, runner = claim_runner(t)
    name = f'g39idp-{t.tag}'
    directory = f'/tmp/{name}'
    try:
        t.log(f'sso-idp fixture on {claim.name}: {image}')
        runner.run(f'umask 077; rm -rf {shlex.quote(directory)}; mkdir -p {shlex.quote(directory)}', timeout=60)
        stage(runner, claim, directory, sources)
        started = runner.run(keycloak_command(name, directory, image, host_name), timeout=600)
        if started.code:
            raise V.SetupError(f'Keycloak did not start on {claim.name}: {t.redact(started.output)[-300:]}')
        ready = runner.run(f'for i in $(seq {READY_BOUND // 3}); do curl -sk -o /dev/null -w %{{http_code}} '
                           f'https://127.0.0.1:{HTTPS_PORT}/realms/ 2>/dev/null | grep -q "^[234]" && exit 0; sleep 3; done; '
                           f'{DOCKER} logs --tail 8 {shlex.quote(name)} 2>&1; exit 1', timeout=READY_BOUND + 60)
        if ready.code:
            raise V.SetupError(f'Keycloak was not ready on {claim.name}: {t.redact(ready.output)[-400:]}')
        browser.install_engine(t, runner.alias, 'chromium')
        t.log(f'sso-idp fixture: console_session.mjs sso {USER} on {claim.name}')
        done = runner.run(session_command(directory, host_name, start, certificate), timeout=SESSION_BOUND + 60)
        if done.code:
            raise V.SetupError(f'the SSO user\'s console session was not made (exit {done.code}): {t.redact(done.stderr)[-300:]}')
        temporary = f'{out}.new'
        try:
            save_state(done.stdout, temporary)
            os.replace(temporary, out)
        finally:
            Path(temporary).unlink(missing_ok=True)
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
