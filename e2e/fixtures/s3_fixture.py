"""A public S3 store for G-31's team bucket: versitygw on one fixed host (E2E_S3_FIXTURE_HOST, an ssh alias of a static
test VM, never a pool claim), served at https://<E2E_S3_FIXTURE_NAME>:<port> with a real Let's Encrypt certificate.

The certificate is issued and renewed on the controller by lego (DNS-01): its exec hook is this module (`python3 -m
e2e.fixtures.s3_fixture dns present|cleanup FQDN VALUE`), which writes the TXT record through the control plane's test
fixtures endpoint (/v1/test-fixtures/dns, the server's own DNS token; only names under the test zone). The same endpoint
keeps the name's A record on the host's address. Nothing else in the zone is touched.

Each run gets its own versitygw process, port, data directory, bucket and root keys. Parallel G-31 copies share the host
by port: each takes one of PORTS with `flock -n` held by its gateway, so at most len(PORTS) copies run at once (the next one
is a setup failure naming the limit). Keys are random per run, written to 0600 files on the controller, and reach
versitygw only in a 0600 env file it reads and deletes before exec; never argv. stop() kills the gateway and removes its
run directory (data, certificate copy, env) and the local key files."""
import dataclasses
import fcntl
import hashlib
import json
import os
import secrets
import shlex
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

from e2e.core import config, verdict as V
from e2e.platforms.ssh import control_options

PORTS = range(9440, 9450)  # opened inbound on the host's network security group (rule s3-fixture)
VGW_VERSION = 'v1.11.0'
VGW_SHA256 = '1f075c9dc92fef232f5b3c7465711ddc5e1b062b2b6df4a3bd246a4be5b35b52'  # versitygw_v1.11.0_Linux_x86_64.tar.gz
BASE = '/var/tmp/s3fix'
ISSUE_LIMIT = 600


@dataclasses.dataclass
class Store:
    endpoint: str
    bucket: str
    access_key_file: str
    secret_key_file: str


def settings():
    host = config.setting('E2E_S3_FIXTURE_HOST', 'SMOKE_S3_FIXTURE_HOST')
    name = config.setting('E2E_S3_FIXTURE_NAME', 'SMOKE_S3_FIXTURE_NAME')
    state = Path(config.setting('E2E_S3_FIXTURE_STATE', 'SMOKE_S3_FIXTURE_STATE',
                                default='~/.config/paperboat-dev/s3-fixture')).expanduser()
    return host, name, state


def fixtures_api():
    """(base url, token file) of the test fixtures endpoint. The token is read by path, never printed."""
    url = config.setting('E2E_FIXTURES_URL', 'SMOKE_FIXTURES_URL', default=config.api_url() + '/v1/test-fixtures')
    return url.rstrip('/'), str(Path(config.setting('E2E_FIXTURES_TOKEN_FILE', 'SMOKE_FIXTURES_TOKEN_FILE')).expanduser())


def call(method, path, body=None, api=None):
    url, token_file = api or fixtures_api()
    request = urllib.request.Request(url + path, method=method, data=None if body is None else json.dumps(body).encode(),
                                     headers={'Authorization': 'Bearer ' + Path(token_file).read_text().strip(),
                                              'Content-Type': 'application/json'})
    with urllib.request.urlopen(request, timeout=30) as answer:
        text = answer.read()
    return json.loads(text)['data'] if text else None


def ssh(host, script, input=None, timeout=120):
    """bash on the host, the script on argv (no secrets in it), secrets only on stdin."""
    return subprocess.run(['ssh', '-o', 'BatchMode=yes', '-o', 'ConnectTimeout=20', *control_options(host), host, script], input=input,
                          capture_output=True, text=True, timeout=timeout, check=False)


def ensure_a_record(host, name, state):
    """The name's A record points at the host's public address (record id kept in the state directory)."""
    done = ssh(host, 'curl -4 -s -m10 https://api.ipify.org')
    address = done.stdout.strip()
    if done.returncode or not address:
        raise V.SetupError(f'cannot read the public address of the S3 fixture host {host}: exit {done.returncode}')
    saved = state / 'a-record.json'
    old = json.loads(saved.read_text()) if saved.exists() else None
    if old and old.get('content') == address:
        try:
            if call('GET', '/dns/' + old['id']).get('content') == address:
                return address
        except urllib.error.HTTPError as error:
            if error.code != 404:
                raise
    made = call('POST', '/dns', {'type': 'A', 'name': name, 'content': address})
    saved.write_text(json.dumps({'id': made['id'], 'content': address}))
    if old:
        call('DELETE', '/dns/' + old['id'])
    return address


def ensure_cert(name, state):
    """lego run (issues, or renews when due; a no-op otherwise) -> (cert path, key path). One lego at a time."""
    lego = config.setting('E2E_S3_FIXTURE_LEGO', 'SMOKE_S3_FIXTURE_LEGO')
    url, token_file = fixtures_api()
    env = {**os.environ, 'EXEC_PATH': str(Path(__file__).with_name('s3_fixture_dns.sh')), 'S3FIX_STATE': str(state),
           'S3FIX_FIXTURES_URL': url, 'S3FIX_FIXTURES_TOKEN_FILE': token_file, 'S3FIX_PYTHON': sys.executable,
           'S3FIX_REPO': str(config.REPO), 'EXEC_PROPAGATION_TIMEOUT': '300', 'EXEC_POLLING_INTERVAL': '10'}
    with open(state / 'lego.lock', 'w') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        done = subprocess.run([lego, 'run', '--accept-tos', '--dns', 'exec', '-d', name, '--path', str(state / 'lego'),
                               '--no-random-sleep'], env=env, capture_output=True, text=True, timeout=ISSUE_LIMIT, check=False)
    cert, key = state / 'lego' / 'certificates' / f'{name}.crt', state / 'lego' / 'certificates' / f'{name}.key'
    if done.returncode or not cert.exists() or not key.exists():
        raise V.SetupError(f'the S3 fixture certificate for {name} was not issued: exit {done.returncode}: '
                           f'{(done.stdout + done.stderr)[-400:]}')
    return cert, key


def dns_hook(action, fqdn, value):
    """lego's exec provider: present writes the challenge TXT record, cleanup removes it (ids kept by fqdn+value)."""
    api = (os.environ['S3FIX_FIXTURES_URL'], os.environ['S3FIX_FIXTURES_TOKEN_FILE'])
    saved = Path(os.environ['S3FIX_STATE']) / ('txt-' + hashlib.sha256(f'{fqdn} {value}'.encode()).hexdigest()[:16])
    if action == 'present':
        saved.write_text(call('POST', '/dns', {'type': 'TXT', 'name': fqdn.rstrip('.'), 'content': value}, api=api)['id'])
    elif action == 'cleanup' and saved.exists():
        call('DELETE', '/dns/' + saved.read_text().strip(), api=api)
        saved.unlink()


def write_secret(directory, name, value):
    path = Path(directory) / name
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w') as out:
        out.write(value + '\n')
    return str(path)


def launch_script(run_dir, bucket):
    """Installs versitygw (pinned, checksummed) once, then starts this run's gateway on the first free port of PORTS.
    The env file (keys, cert paths) arrives on stdin, is read by the gateway's shell and deleted before exec. Prints the
    port, or exits 75 when every port is taken."""
    tarball = f'versitygw_{VGW_VERSION}_Linux_x86_64'
    url = f'https://github.com/versity/versitygw/releases/download/{VGW_VERSION}/{tarball}.tar.gz'
    q = shlex.quote
    return f'''set -eu
umask 077
bin={BASE}/bin/versitygw-{VGW_VERSION}
if [ ! -x "$bin" ]; then
  mkdir -p {BASE}/bin; d=$(mktemp -d); trap 'rm -rf "$d"' EXIT
  curl -fsSL -m 120 -o "$d/v.tgz" {q(url)}
  echo "{VGW_SHA256}  $d/v.tgz" | sha256sum -c --quiet
  tar -xzf "$d/v.tgz" -C "$d" && install -m 755 "$d/{tarball}/versitygw" "$bin.tmp" && mv "$bin.tmp" "$bin"
fi
run={q(run_dir)}
mkdir -p "$run/data/{bucket}"
cat > "$run/env"
for port in {' '.join(str(p) for p in PORTS)}; do
  setsid flock -n -E 75 {BASE}/port-$port.lock sh -c 'set -a; . "$1/env"; rm -f "$1/env"; VGW_PORT=:$2; exec "$3" posix --nometa "$1/data"' \
    s3fix "$run" "$port" "$bin" > "$run/log" 2>&1 < /dev/null &
  pid=$!
  sleep 1
  if kill -0 "$pid" 2>/dev/null; then echo "$pid" > "$run/pid"; echo "$port"; exit 0; fi
  wait "$pid" || [ $? -eq 75 ] || {{ tail -5 "$run/log" >&2; exit 1; }}
done
exit 75'''


def stop_script(run_dir):
    q = shlex.quote(run_dir)
    return (f'pid=$(cat {q}/pid 2>/dev/null) && kill -TERM -- -"$pid" 2>/dev/null; sleep 1; '
            f'[ -n "${{pid:-}}" ] && kill -KILL -- -"$pid" 2>/dev/null; rm -rf {q}; [ ! -e {q} ]')


def start(t, bucket=None):
    """Starts this run's store; cleanup stops it and removes its data and keys. -> Store."""
    host, name, state = settings()
    state.mkdir(parents=True, exist_ok=True, mode=0o700)
    ensure_a_record(host, name, state)
    cert, key = ensure_cert(name, state)
    run_id = t.unique('s3fix')
    bucket = bucket or run_id.lower()
    access, secret = t.secret(secrets.token_hex(10).upper()), t.secret(secrets.token_urlsafe(30))
    keys = tempfile.mkdtemp(prefix='s3fix-keys-')
    t.cleanup(lambda: shutil.rmtree(keys, ignore_errors=True), 'remove the S3 fixture key files')
    store = Store('', bucket, write_secret(keys, 'access', access), write_secret(keys, 'secret', secret))
    run_dir = f'{BASE}/runs/{run_id}'
    t.cleanup(lambda: stop(host, run_dir), f'stop the S3 fixture {run_id} on {host}')
    # cert and key go into the run directory first, then the env file names them.
    ship = ssh(host, f'umask 077; mkdir -p {shlex.quote(run_dir)} && cat > {shlex.quote(run_dir)}/tls.pem',
               input=cert.read_text() + key.read_text())
    if ship.returncode:
        raise V.SetupError(f'cannot copy the S3 fixture certificate to {host}: {ship.stderr[-300:]}')
    env = (f'ROOT_ACCESS_KEY_ID={access}\nROOT_SECRET_ACCESS_KEY={secret}\nVGW_REGION=us-east-1\n'
           f'VGW_CERT={run_dir}/tls.pem\nVGW_KEY={run_dir}/tls.pem\n')
    done = ssh(host, launch_script(run_dir, bucket), input=env, timeout=300)
    if done.returncode == 75:
        raise V.SetupError(f'all {len(PORTS)} S3 fixture ports on {host} are taken by other runs; retry when one ends')
    if done.returncode or not done.stdout.strip().isdigit():
        raise V.SetupError(f'the S3 fixture did not start on {host}: exit {done.returncode}: {t.redact(done.stderr)[-300:]}')
    store.endpoint = f'https://{name}:{done.stdout.strip()}'
    wait_ready(store.endpoint)
    return store


def wait_ready(endpoint, seconds=60):
    """The gateway answers over verified TLS (an unsigned request gets 403; any HTTP answer means ready)."""
    deadline = time.time() + seconds
    while True:
        try:
            urllib.request.urlopen(endpoint + '/', timeout=10)
            return
        except urllib.error.HTTPError:
            return
        except (urllib.error.URLError, OSError) as error:
            if time.time() > deadline:
                raise V.SetupError(f'the S3 fixture at {endpoint} did not answer over TLS: {error}')
            time.sleep(2)


def stop(host, run_dir):
    done = ssh(host, stop_script(run_dir))
    if done.returncode:
        raise RuntimeError(f'the S3 fixture run {run_dir} on {host} was not removed: exit {done.returncode}')


if __name__ == '__main__' and sys.argv[1:2] == ['dns']:
    dns_hook(*sys.argv[2:5])
