"""G-59: behind a TLS-inspecting proxy and firewall (fixtures/tls-inspect/), temporary tunnels, tunnels, ssh and exec use the 443 HTTPS tunnel."""
import json
import re
import shlex
import urllib.error
import urllib.request

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build
from e2e.platforms.windows import ps_quote
from e2e.suites.golden import common, g13_ssh, lifecycle

PROXY_PORT = 8899
PROXY_URL = f'http://127.0.0.1:{PROXY_PORT}'
NO_PROXY = 'localhost,127.0.0.1,::1'
PROXY_ENV = {
    'HTTPS_PROXY': PROXY_URL,
    'HTTP_PROXY': PROXY_URL,
    'NO_PROXY': NO_PROXY,
    'https_proxy': PROXY_URL,
    'http_proxy': PROXY_URL,
    'no_proxy': NO_PROXY,
}
RIG_DIR = config.REPO / 'e2e' / 'fixtures' / 'tls-inspect'
RIG_FILES = ('rig.sh', 'rig.ps1', 'addon.py')
TUNNEL_LABEL = re.compile(r'[a-z0-9](?:[a-z0-9-]*[a-z0-9])?-[a-z0-9](?:[a-z0-9-]*[a-z0-9])?')
SERVE_BOUND = 120
STOP_BOUND = 60


def runtime_base_domain(opener=urllib.request.urlopen):
    """The server's configured runtime_base_domain from GET /v1/client-configuration."""
    request = urllib.request.Request(config.api_url() + '/v1/client-configuration',
                                     headers={'User-Agent': 'paperboat-golden-e2e'})
    try:
        with opener(request, timeout=30) as response:
            body = json.loads(response.read().decode())
    except (OSError, urllib.error.HTTPError, ValueError) as problem:
        raise V.SetupError(f'GET /v1/client-configuration failed: {problem}') from None
    domain = ((body.get('data') or {}) if isinstance(body, dict) else {}).get('runtime_base_domain')
    if not isinstance(domain, str) or not domain.strip('.'):
        raise V.SetupError(f'client-configuration returned no runtime_base_domain: {body!r}')
    return domain.strip('.').lower()


def connect_hosts(proxy_log):
    """(host, port) pairs from mitmproxy addon.py CONNECT lines."""
    found = []
    for line in (proxy_log or '').splitlines():
        fields = line.split('\t')
        if len(fields) >= 3 and fields[1] == 'CONNECT':
            target = fields[2].strip()
            host, sep, port = target.rpartition(':')
            if sep and port.isdigit():
                found.append((host.strip('[]').lower(), port))
    return found


def tunnel_connect_problems(connects, base_domain):
    """Assert proxy.log saw CONNECT <region>-<label>.<runtime_base_domain>:443 and never :7272 or :7274."""
    problems = []
    if not connects:
        return ['mitmproxy proxy.log recorded no CONNECT requests']
    direct = [f'{host}:{port}' for host, port in connects if port in ('7272', '7274')]
    if direct:
        problems.append(f'proxy.log saw direct carrier/relay CONNECT to :7272/:7274: {", ".join(sorted(set(direct)))}')
    suffix = '.' + base_domain.strip('.').lower()
    tunnels = [
        f'{host}:{port}' for host, port in connects
        if port == '443' and host.endswith(suffix)
        and (label := host[:-len(suffix)])
        and not label.startswith('machine-')
        and TUNNEL_LABEL.fullmatch(label)
    ]
    if not tunnels:
        seen = ', '.join(sorted({f'{h}:{p}' for h, p in connects})[:15])
        problems.append(f'proxy.log had no CONNECT to <region>-<label>{suffix}:443 (saw: {seen})')
    return problems


def stage_rig(device):
    """Copy fixtures/tls-inspect/{rig.sh,rig.ps1,addon.py} onto `device` -> staged directory path."""
    sources = {}
    for name in RIG_FILES:
        path = RIG_DIR / name
        if not path.is_file():
            raise V.SetupError(f'missing {path}: the TLS rig lives in-tree at fixtures/tls-inspect/ in this checkout')
        sources[name] = path.read_bytes()
    directory = device.path(device.workdir, 'tls-inspect')
    if device.is_windows:
        device.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(directory)} | Out-Null', timeout=60).ok()
    else:
        device.sh(f'mkdir -p {shlex.quote(str(directory))}', timeout=60).ok()
    for name, data in sources.items():
        device.write(device.path(directory, name), data)
    return directory


def rig_cmd(device, staged, verb, timeout=180):
    if device.is_windows:
        return device.sh(f'& {ps_quote(device.path(staged, "rig.ps1"))} {verb}', timeout=timeout)
    return device.sh(f'sudo -n bash {shlex.quote(str(device.path(staged, "rig.sh")))} {verb}', timeout=timeout)


def proxy_log_text(device):
    if device.is_windows:
        return device.sh('Get-Content -Raw -ErrorAction SilentlyContinue C:/pbrig/proxy.log', timeout=60).stdout
    return device.sh('sudo -n cat /opt/pbrig/proxy.log 2>/dev/null || true', timeout=60).stdout


def save_rig_evidence(t, device, staged):
    evidence = t.dir / 'evidence'
    evidence.mkdir(exist_ok=True)
    log_text = proxy_log_text(device)
    status_text = rig_cmd(device, staged, 'status', timeout=120).output
    (evidence / 'pbrig-proxy.log').write_text(t.redact(log_text), encoding='utf-8')
    (evidence / 'pbrig-status.txt').write_text(t.redact(status_text), encoding='utf-8')
    return log_text


def ssh_trust_and_echo(t, client, target, marker, env=None):
    """Run `echo <marker>` over `pb ssh`, trusting a pending host key once if prompted."""
    def ready():
        done = client.pb('ssh', target.name, '--', 'exit 0', timeout=120, env=env)
        pending = g13_ssh.PENDING.search(done.stdout + done.stderr)
        if pending:
            common.pb_json(t, client, 'ssh', 'trust-host', target.name, '--fingerprint', pending[2],
                           '--json', timeout=90, env=env)
            return False
        assert done.code == 0, f'pb ssh exit {done.code}: {(done.stderr or done.stdout)[-500:]}'
        return True
    t.wait_until(ready, 120, f'pb ssh {target.name} ready', interval=5)
    out = client.pb('ssh', target.name, '--', f'echo {marker}', timeout=240, env=env).ok().stdout
    t.check(marker in out, f'pb ssh to {target.name} missing marker {marker}: {out[-400:]}')


def temporary_and_tunnel(t, rigged, env):
    """A temporary tunnel and a tunnel from the rigged host serve the local origin, then tear down. env is the proxy env
    of the mode under test (None in pac mode: the system PAC must carry pb)."""
    body = f'PB_G59_WEB_{t.unique("web")}'
    port = rigged.serve_http(body)
    temporary = common.pb_json(t, rigged, 'tunnel', str(port), '--background', '--ttl', '30m', '--json',
                             timeout=300, env=env)
    temporary_id = temporary['id']
    temporary_url = temporary['stable_endpoint'].rstrip('/')
    live_temporary = [temporary_id]
    t.cleanup(lambda: live_temporary and common.pb_json(t, rigged, 'tunnel', 'delete', live_temporary[0], '--json',
                                                      timeout=120, env=env), f'temporary tunnel {temporary_id}')
    common.access_key(t, rigged, temporary_id, temporary_url, env=env)
    if t.broken('origin-down'):
        rigged.stop_http(port)
    t.wait_until(common.serves(temporary_url + '/', body), SERVE_BOUND, f'{temporary_url} to serve', interval=3)
    common.pb_json(t, rigged, 'tunnel', 'delete', temporary_id, '--json', timeout=120, env=env)
    live_temporary.clear()
    t.wait_until(common.gone(temporary_url + '/', body), STOP_BOUND, f'{temporary_url} to stop', interval=3)

    tun = common.pb_json(t, rigged, 'tunnel', 'create', t.unique('g59tun'), '--port', str(port), '--ttl',
                         '30m', '--wait', '--timeout', '120s', '--json', timeout=300, env=env)
    tun_id = tun['tunnel']['id']
    tun_url = tun['tunnel']['stable_endpoint'].rstrip('/')
    live_tunnel = [tun_id]
    t.cleanup(lambda: live_tunnel and common.pb_json(t, rigged, 'tunnel', 'delete', live_tunnel[0], '--yes', '--json',
                                                     timeout=150, env=env), f'tunnel {tun_id}')
    common.access_key(t, rigged, tun_id, tun_url, env=env)
    t.wait_until(common.serves(tun_url + '/', body), SERVE_BOUND, f'{tun_url} to serve', interval=3)
    common.pb_json(t, rigged, 'tunnel', 'delete', tun_id, '--yes', '--json', timeout=150, env=env)
    live_tunnel.clear()
    t.wait_until(common.gone(tun_url + '/', body), STOP_BOUND, f'{tun_url} to stop', interval=3)


@golden('G-59', title='TLS-inspecting proxy rig: temporary tunnels, tunnel, ssh and exec use the 443 HTTPS tunnel',
        platforms=P.HOSTS,
        asserts=['mitmproxy + OS proxy + firewall drop rig blocks direct HTTPS and UDP and intercepts TLS',
                 'pb installs and pairs behind the TLS-inspection rig',
                 'ping, exec and ssh work in both directions behind the rig',
                 'the OS trust store carries the company CA: pb works through the inspecting proxy with it, '
                 'fails bounded naming certificate trust without it, and works again once restored',
                 'a temporary and a lasting tunnel serve the local origin through the rig and tear down',
                 'in pac mode pb works through the system PAC with no proxy env vars (macOS, Windows; Linux pac is env)',
                 'mitmproxy proxy.log shows CONNECT to <region>-<label>.<runtime_base_domain>:443 and none to :7272 or :7274'],
        timeout=1800, needs=['account', 'devices:2'],
        breaks={'origin-down': 'the local origin is stopped before the public temporary and lasting tunnel are fetched',
                'ca-untrusted': 'the mitmproxy CA is removed from the OS store before the trust step proves pb fails through the proxy'},
        proof_pending='not yet run with sabotage switch on a real rigged host')
def run(t):
    account = t.account()
    # Claim the Linux peer before any scarce macOS/Paid Windows rigged host (fixtures/devices.py).
    outside = t.machine(account, 'outside', platform=P.LINUX)
    rigged = t.device('rigged')
    saved = {'log': None}

    with t.setup('stage and start the TLS-inspection proxy and firewall rig'):
        staged = stage_rig(rigged)

        def teardown():
            try:
                if saved['log'] is None:
                    saved['log'] = save_rig_evidence(t, rigged, staged)
            finally:
                rig_cmd(rigged, staged, 'down', timeout=300).ok()

        t.cleanup(teardown, 'TLS-inspection rig down')
        rig_cmd(rigged, staged, 'up env', timeout=600).ok()

    with t.step('the TLS-inspection rig blocks direct HTTPS and UDP and intercepts TLS'):
        rig_cmd(rigged, staged, 'verify', timeout=180).ok()

    with t.step('pb installs and pairs behind the TLS-inspection rig'):
        rigged.install_build(build.manifest()).ok()
        name = t.unique('g59')
        rigged.pair(name, t.secret(account.enrollment_token()), env=PROXY_ENV).ok()
        lifecycle.wait_online(t, account, name)

    with t.step('ping, exec and ssh work in both directions behind the rig', independent=True):
        rigged.pb('ping', outside.name, '--timeout', '60s', timeout=180, env=PROXY_ENV).ok()
        for direction, client, target, env in (
                (f'{rigged.platform}->linux', rigged, outside, PROXY_ENV),
                (f'linux->{rigged.platform}', outside, rigged, None)):
            marker = f'PB_G59_EXEC_{t.unique("ex")}'
            out = client.pb('exec', target.name, '--timeout', '60s', '--', *target.echo(marker),
                            timeout=180, env=env).ok().stdout
            t.check(marker in out, f'pb exec ({direction}) missing marker {marker}: {out[-400:]}')
            ssh_trust_and_echo(t, client, target, f'PB_G59_SSH_{t.unique("sh")}', env=env)

    with t.step('the OS trust store carries the company CA: pb works through the inspecting proxy with it, '
                'fails bounded naming certificate trust without it, and works again once restored',
                independent=True):
        # trusted: a pb call that must go through the inspecting proxy (its TLS intercepted) succeeds
        rigged.pb('ping', outside.name, '--timeout', '60s', timeout=180, env=PROXY_ENV).ok()
        rig_cmd(rigged, staged, 'untrust', timeout=300).ok()
        try:
            # a fresh daemon reads the store as it is now; a running one may hold the pool it loaded at start
            rigged.daemon_restart()
            untrusted = rigged.pb('ping', outside.name, '--timeout', '60s', timeout=150, env=PROXY_ENV)
            if t.broken('ca-untrusted'):
                untrusted.ok()  # the sabotage: pb must fail here, at this step
            t.check(untrusted.code != 0,
                    f'pb ping succeeded with the company CA untrusted: {untrusted.output[-400:]}')
            words = (untrusted.stdout + untrusted.stderr).lower()
            t.check('certificate' in words and ('unknown authority' in words or 'trust' in words),
                    f'pb ping failed but its error does not name certificate trust: '
                    f'{(untrusted.stdout + untrusted.stderr)[-500:]}')
        finally:
            rig_cmd(rigged, staged, 'trust', timeout=300).ok()
            rigged.daemon_restart()
        rigged.pb('ping', outside.name, '--timeout', '60s', timeout=180, env=PROXY_ENV).ok()

    with t.step('a temporary and a lasting tunnel serve through the rig and tear down', independent=True):
        temporary_and_tunnel(t, rigged, PROXY_ENV)

    with t.step('pac mode: pb works through the system PAC with no proxy env vars', independent=True):
        if t.platform == P.LINUX:
            # Linux has no system PAC: the rig's pac is env there, already proven above
            t.note('pac_mode', 'linux: rig pac is env (no system PAC)')
        else:
            # keep the env-mode proxy.log: up pac starts a fresh mitmproxy with a fresh log
            saved['log'] = proxy_log_text(rigged)
            rig_cmd(rigged, staged, 'down', timeout=300).ok()
            rig_cmd(rigged, staged, 'up pac', timeout=600).ok()
            rig_cmd(rigged, staged, 'verify', timeout=180).ok()
            # rig down unset every proxy env var, so a fresh daemon has none: only the system PAC can carry pb
            rigged.daemon_restart()
            rigged.pb('ping', outside.name, '--timeout', '60s', timeout=180).ok()
            marker = f'PB_G59_PAC_{t.unique("pac")}'
            out = rigged.pb('exec', outside.name, '--timeout', '60s', '--', *outside.echo(marker),
                            timeout=180).ok().stdout
            t.check(marker in out, f'pb exec (pac) missing marker {marker}: {out[-400:]}')
            ssh_trust_and_echo(t, rigged, outside, f'PB_G59_PACSSH_{t.unique("pacsh")}')
            temporary_and_tunnel(t, rigged, None)

    with t.step('mitmproxy proxy.log shows CONNECT to <region>-<label>.<runtime_base_domain>:443 and none to :7272 or :7274',
                independent=True):
        # both modes: the pac phase restarted the proxy with a fresh log, the env one was kept aside
        log_text = (saved['log'] or '') + save_rig_evidence(t, rigged, staged)
        saved['log'] = log_text
        base = runtime_base_domain()
        problems = tunnel_connect_problems(connect_hosts(log_text), base)
        t.check(not problems, '; '.join(problems))
