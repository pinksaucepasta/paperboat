"""Helpers the golden rows share. Not a test module (no g##_ prefix)."""
import json
import shlex
import ssl
import urllib.error
import urllib.request
from urllib.parse import urlsplit


def document(text):
    """The last JSON document pb printed: a whole pretty-printed document, or the last JSON line."""
    stripped = text.strip()
    try:
        return json.loads(stripped)
    except ValueError:
        pass
    decoder = json.JSONDecoder()
    starts = [position for position, character in enumerate(stripped)
              if character == '{' and (position == 0 or stripped[position - 1] == '\n')]
    for start in reversed(starts):
        try:
            return decoder.raw_decode(stripped[start:])[0]
        except ValueError:
            continue
    raise AssertionError(f'no JSON in the command output: {stripped[-800:]!r}')


def payload(value):
    """pb's --json receipts are either the object itself or {"ok": true, "data": {...}}."""
    if isinstance(value, dict) and 'ok' in value and 'data' in value:
        return value['data']
    return value


def pb_json(t, device, *args, timeout=60, input=None, env=None):
    """Run pb --json on the device, require exit 0 and ok, return the data."""
    result = device.pb(*args, timeout=timeout, input=input, env=env)
    t.check(result.code == 0, f'pb {" ".join(args)} exit {result.code}: {(result.stdout + result.stderr)[-800:]}')
    value = document(result.stdout)
    t.check(not (isinstance(value, dict) and value.get('ok') is False), f'pb {" ".join(args)} said ok=false: {value}')
    return payload(value)


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


KEY_HEADER = 'Paperboat-Access-Token'
_ACCESS_KEYS = {}  # host of a public link -> the access key fetch() sends to it


def access_key(t, device, kind, item, url, env=None):
    """Makes an access key for the `kind` (tunnel or temporary tunnel) `item`, for fetch() to send to its address: the run's
    accounts are on the Free plan, where a link is open to its people only and code needs a key. Returns the key."""
    made = pb_json(t, device, kind, 'key', 'create', item, t.unique('key'), '--json', timeout=90, env=env)
    _ACCESS_KEYS[urlsplit(url).hostname] = secret = t.secret(made['secret'])
    return secret


def key_of(host):
    """The access key access_key() made for this host, or ''."""
    return _ACCESS_KEYS.get(host, '')


def fetch(url, timeout=20, follow=False, limit=1 << 20, key=None):
    """A GET from the controller: (status, headers, body). A connection problem is status 0 + the error. No cookies: a
    signed-out stranger's request, with the access key of a link that has one from access_key(); key='' sends none."""
    key = key_of(urlsplit(url).hostname) if key is None else key
    headers = {KEY_HEADER: key} if key else {}
    handlers = [urllib.request.HTTPSHandler(context=ssl.create_default_context())]
    if not follow:
        handlers.append(_NoRedirect())
    opener = urllib.request.build_opener(*handlers)
    request = urllib.request.Request(url, headers={'User-Agent': 'paperboat-golden-e2e', 'Cache-Control': 'no-store', **headers})
    try:
        with opener.open(request, timeout=timeout) as response:
            return response.status, dict(response.headers), response.read(limit)
    except urllib.error.HTTPError as error:
        return error.code, dict(error.headers), error.read(limit)
    except (OSError, ValueError) as error:
        return 0, {}, f'{type(error).__name__}: {error}'.encode()


def serves(url, body):
    """A probe for wait_until: the URL answers 200 with exactly this body."""
    def probe():
        status, _, got = fetch(url)
        assert status == 200 and got.strip() == body.encode(), f'GET -> {status} {got[:200]!r}'
        return True
    return probe


def gone(url, body):
    """A probe: the URL no longer serves the origin's body (any other answer, but not a 200 with the body)."""
    def probe():
        status, _, got = fetch(url)
        assert not (status == 200 and body.encode() in got), 'the URL still serves the origin'
        return str(status) or 'no answer'
    return probe


def typed(url, status, code, text):
    """A probe for wait_until: the URL answers exactly `status`, carries X-Paperboat-Error `code` and shows `text`.
    The edge's typed answer for an expected state (a dead app, a stopped machine): the visitor page names the
    state, never an untyped server fault."""
    def probe():
        got, headers, body = fetch(url)
        error = {k.lower(): v for k, v in headers.items()}.get('x-paperboat-error', '')
        assert got == status and error == code and text.encode() in body, \
            f'GET -> {got} X-Paperboat-Error={error!r} {body[:160]!r}'
        return True
    return probe


def sign_in(t, device, account):
    """A signed-in CLI for `account`, the way a user gets one. Some pairing paths already leave the CLI signed in;
    where one does not, `pb login`, approved in the account's browser. A session for another account is refused."""
    status = pb_json(t, device, 'auth', 'status', '--json')
    how = 'already signed in'
    if status.get('signed_in') is not True:
        how = 'pb login'
        process = device.spawn_pb('login', '--no-browser', '--json')
        match = process.expect(r'"approval_url"\s*:\s*("(?:[^"\\]|\\.)*")', 90)
        url = t.secret(json.loads(match[1]))
        account.approve_cli_login(url)
        result = process.wait(120)
        t.check(result.code == 0, f'pb login on {device.label} exit {result.code}: {result.stdout[-600:]}')
        status = pb_json(t, device, 'auth', 'status', '--json')
    t.check(status.get('signed_in') is True, f'auth status on {device.label}: signed_in is not true')
    signed = (status.get('account') or {}).get('id')
    if account.account_id and signed:
        t.equal(signed, account.account_id, f'the account {device.label} is signed in to')
    t.note(f'signin_{device.platform}', how)
    return status


def pairs(t, account):
    """Two signed-in machines and the directions to assert between them: [(client, target)].

    Linux and containers: two fresh machines of the platform, one direction. macOS and Windows: one runner of the
    platform and a Linux peer, both directions, so the platform is exercised as the CLI and as the daemon. The peer is
    set up whole before the platform's runner is claimed (a Mac is claimed last)."""
    from e2e.core import platforms as P
    if t.platform in (P.MACOS, P.WINDOWS):
        peer = t.machine(account, 'peer', platform=P.LINUX)
        with t.setup('pb login on the peer'):
            sign_in(t, peer, account)
        subject = t.machine(account, 'subject')
        with t.setup('pb login on the machine under test'):
            sign_in(t, subject, account)
        return [(subject, peer), (peer, subject)]
    source = t.machine(account, 'source')
    target = t.machine(account, 'target')
    with t.setup('pb login on the client'):
        sign_in(t, source, account)
    return [(source, target)]


def single(t, account, role='machine'):
    """One signed-in machine of the platform, for rows about what a machine does with itself."""
    machine = t.machine(account, role)
    with t.setup(f'pb login on the {role}'):
        sign_in(t, machine, account)
    return machine


def posix_or(device, posix, windows):
    """argv that runs `posix` under sh on the device, or `windows` under cmd.exe on a Windows one."""
    return ['cmd', '/d', '/c', windows] if device.is_windows else ['sh', '-c', posix]


def quoted(device, text):
    """One word for the device's own interactive shell or sh() script."""
    return "'" + text.replace("'", "''") + "'" if device.is_windows else shlex.quote(text)


def random_file(device, path, size):
    """A file of `size` random bytes made on the device (never sent over ssh); returns its sha256."""
    if device.is_windows:
        quoted = "'" + path.replace("'", "''") + "'"
        device.sh(f'$b = New-Object byte[] {int(size)}; (New-Object Random).NextBytes($b); '
                  f'[IO.File]::WriteAllBytes({quoted}, $b)', timeout=180).ok()
    else:
        device.sh(f'head -c {int(size)} /dev/urandom > {shlex.quote(path)}', timeout=180).ok()
    return device.sha256(path)


def config_sync_apply(t, machine):
    """`pb config sync apply` with --yes (golden suites run without a terminal)."""
    return pb_json(t, machine, 'config', 'sync', 'apply', '--yes', '--json', timeout=180)


def allow_trust_without_dialog(t, machine):
    """macOS: browser HTTPS trust asks for approval in a dialog at the Mac's screen, which nobody in a run can answer.
    Stand in for the person there as G-27 and tools/tls-inspect/rig.sh do: the admin trust right is allow for this cell,
    restored as found (the restore is registered first, so it runs on every exit path)."""
    saved = machine.path(machine.workdir, 'golden-trust-settings.admin.plist')
    machine.sh(f'sudo -n security authorizationdb read com.apple.trust-settings.admin > {shlex.quote(saved)}',
               timeout=60).ok()

    def restore_right():
        if machine.exists(saved):
            machine.sh(f'sudo -n security authorizationdb write com.apple.trust-settings.admin < {shlex.quote(saved)}',
                       timeout=60).ok()
            machine.sh(f'rm -f {shlex.quote(saved)}', timeout=60).ok()
    t.cleanup(restore_right, 'restore the trust-settings.admin rule as found')
    machine.sh('sudo -n security authorizationdb write com.apple.trust-settings.admin allow', timeout=60).ok()
