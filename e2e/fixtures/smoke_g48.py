"""G-48 helpers: the limits, the refusal and burst checks, and the device-side scripts the row runs. Pure where it can be."""
import json
import shlex

OK_BYTES = (5 << 20) - (100 << 10)   # 4.9 MiB: syncs
BIG_BYTES = (5 << 20) + 1            # one byte over the 5 MiB config file limit: refused
NAME_129 = 'G48_' + 'A' * 125        # 129 bytes: one over the 128-byte ENV name limit
VALUE_OVER = 'v' * ((256 << 10) + 1)  # one byte over the 256 KiB live limit of an ENV value
TTL_OVER = '25h'                     # over the 24 h temporary tunnel maximum
LEAKS = ('goroutine', '.go:', 'sql:', 'pq:', 'dial tcp', 'runtime error', 'panic:')


def refusal_problem(code, text):
    """'' when a refused command was refused cleanly (non-zero exit, no raw Go error in its output); else why not."""
    if code == 0:
        return 'it was accepted (exit 0)'
    for leak in LEAKS:
        if leak in text:
            return f'a raw error leaked ({leak!r}): {text[-300:]}'
    return ''


def burst_script(url):
    """Python run on the device with `python3 -I -`: GET url 15 times, then one JSON line of the answers."""
    return f'''import json, urllib.error, urllib.request
results = []
for _ in range(15):
    try:
        with urllib.request.urlopen({url!r}, timeout=20) as response:
            results.append([response.status, None, ''])
    except urllib.error.HTTPError as error:
        results.append([error.code, error.headers.get('Retry-After'), error.read(300).decode('utf-8', 'replace')])
print(json.dumps({{'check': 'signin-burst', 'results': results}}))
'''


def parse_burst(output):
    """-> {'index', 'retry_after', 'rate_limited'} of the first 429 in the burst, or None when no request was limited."""
    data = None
    for line in output.splitlines():
        if line.startswith('{'):
            try:
                candidate = json.loads(line)
            except ValueError:
                continue
            if isinstance(candidate, dict) and candidate.get('check') == 'signin-burst':
                data = candidate
    if data is None:
        raise ValueError('no burst result in the output: ' + output[-300:])
    for index, (status, retry_after, body) in enumerate(data['results']):
        if status == 429:
            return {'index': index, 'retry_after': retry_after, 'rate_limited': 'rate_limited' in body}
    return None


def retry_after_ok(value):
    """Retry-After is whole seconds, at least 1 (router_02.go writeRateLimited)."""
    return value is not None and str(value).isdigit() and int(value) >= 1


def repo_script(root, ok=True):
    """Shell run on the device: a bare Git repository under root whose cfg/ holds a 5 MiB + 1 byte file and, when ok,
    a 4.9 MiB file. Only the files pushed reach the machine."""
    add = 'cfg/big.bin' + (' cfg/ok.bin' if ok else '')
    return f'''set -e
R={shlex.quote(root)}
rm -rf "$R"; mkdir -p "$R/work"
git init -q --bare -b main "$R/repo.git"
cd "$R/work"; git init -q -b main; git config user.email e2e@example.test; git config user.name e2e
mkdir cfg; head -c {OK_BYTES} /dev/urandom > cfg/ok.bin; head -c {BIG_BYTES} /dev/urandom > cfg/big.bin
git add {add}; git commit -qm seed; git remote add origin "$R/repo.git"; git push -q origin main
'''


def machine_file(repository_id, out):
    """The device's config sync file (what `pb config sync path` names): both files, pulled from one repository into out/."""
    paths = {f'cfg/{name}': {'local_path': f'{out}/{name}', 'kind': 'file'} for name in ('ok.bin', 'big.bin')}
    return json.dumps({'version': 1, 'enabled': True, 'automatic_updates': True, 'mode': 'bidirectional',
                       'pull': {'repository_id': repository_id}, 'push': {'repository_id': repository_id}, 'paths': paths})
