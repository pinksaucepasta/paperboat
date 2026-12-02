#!/usr/bin/env python3
"""uninstall_fresh.py HOST BINARY [--keep] [--foreign]  (check id: uninstall-fresh, CHECKLIST F1-09 / C021, PB-U1)

A fresh throwaway systemd container on HOST (image SMOKE_CT_IMAGE): BINARY is installed and paired as the container user (SMOKE_CT_USER; a
throwaway machine of the account HOST's pb is signed in to, or of $FRESH_MINT's), the privileged uninstall inventory
is recorded (it must see the install), then the command a user runs, `pb uninstall --confirmation 'UNINSTALL PAPERBOAT'
--hostname <h> --json`, removes it. Every leftover is listed, none stops the check:
  uninstall_inventory.py (services, files, CA trust, firewall, manuals, credentials, ssh config, processes), a sweep of
  the whole container for anything named paperboat and for a `pb` binary, system and user systemd units, sockets and
  listeners, processes, accounts/groups the installer added, the Inbox (a sentinel file must survive), the server-side
  machine record (gone or revoked). Then a reinstall + re-pair in the same container must end with a healthy doctor.
The container is removed and every machine revoked by exact id (pb machine revoke, then listed by id) on every exit path;
--keep leaves both for triage. Every leftover path is stat'ed/ls'ed to stderr (owner, times, processes) before the reinstall. Nothing secret is printed or kept
(the enrollment token only travels through 0600 files, fresh_pair_lib.sh pair_user).
--foreign (check id uninstall-foreign-files): before the uninstall, foreign files are planted as the user in every Paperboat directory
(PLANT); they must survive byte-identical, be listed in `left_in_place`, and everything else there must be gone (JUDGE).
Prints one JSON line {"check":"uninstall-fresh","status":PASS|FAIL,"leftovers":[...],"machine_id":...}; exit 1 on FAIL.
env: SMOKE_CT_IMAGE/USER/UID/DOCKER (ct_env.py); SMOKE_CT_DOCKER=docker when HOST's user needs no sudo for docker; FRESH_MINT as in fresh_pair_lib.sh.
Not for a paired device: it only ever touches its own container and the machines it paired.
"""
import json
import os
from pathlib import Path
import re
import shlex
import subprocess
import sys
import time

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
from results_dir import results_dir
from ct_env import CT_DOCKER as DOCKER, CT_EXEC as USER_EXEC, CT_HOME, CT_IMAGE, CT_RUNDIR, CT_UID, CT_USER
PB = f'{CT_HOME}/.local/bin/pb'
REGISTRATION = f'{CT_HOME}/.local/state/paperboat/runtime/machine-registration.json'
SENTINEL = '.pb-uninstall-proof'

# Runs as root in the container, prints `LEFT<TAB>kind<TAB>detail` per leftover. The Inbox, and the directories that hold
# it, are the documented exception.
SCAN = r'''
INBOX=${INBOX:?}
left() { printf 'LEFT\t%s\t%s\n' "$1" "$2"; }
kept() { case "$1" in "$INBOX"|"$INBOX"/*) return 0 ;; esac; case "$INBOX/" in "$1"/*) return 0 ;; esac; return 1; }
find / \( -path /proc -o -path /sys -o -path /dev \) -prune -o \
  \( -iname '*paperboat*' -o \( -name pb \( -type f -o -type l \) ! -path @HOME@/pb \) \) -print 2>/dev/null |
while IFS= read -r p; do
  kept "$p" && continue
  if [ -S "$p" ]; then k=socket
  else case "$p" in
    */pb) k=binary ;;
    /etc/systemd/*|/usr/lib/systemd/*|/run/systemd/*|*/.config/systemd/*|*.service|*.socket|*.timer) k=unit-file ;;
    /etc/ssl/*|*ca-certificates*) k=ca-trust ;;
    *) k=file ;;
  esac; fi
  left "$k" "$p"
done
systemctl list-unit-files --plain --no-legend --no-pager 'paperboat*' 2>/dev/null | while read -r u _; do left unit "system:$u"; done
systemctl list-units --all --plain --no-legend --no-pager 'paperboat*' 2>/dev/null | while read -r u _; do left unit "system-loaded:$u"; done
U="runuser -u @USER@ -- env XDG_RUNTIME_DIR=@RUNDIR@"
$U systemctl --user list-unit-files --plain --no-legend --no-pager 'paperboat*' 2>/dev/null | while read -r u _; do left unit "user:$u"; done
$U systemctl --user list-units --all --plain --no-legend --no-pager 'paperboat*' 2>/dev/null | while read -r u _; do left unit "user-loaded:$u"; done
ss -xanH 2>/dev/null | grep -i paperboat | cut -c1-160 | while IFS= read -r l; do left socket "$l"; done
ss -tulnpH 2>/dev/null | grep -E 'users:\(\("(pb|paperboat[^"]*)"' | cut -c1-160 | while IFS= read -r l; do left listener "$l"; done
ps -eo pid=,comm= | awk '$2=="pb" || tolower($2) ~ /paperboat/ {print $1" "$2}' | while IFS= read -r l; do left process "$l"; done
'''.replace('@HOME@', CT_HOME).replace('@USER@', CT_USER).replace('@RUNDIR@', CT_RUNDIR)
# Foreign files, planted as the user in every Paperboat directory that exists after install+pair (the contract of the
# uninstall-preserves-foreign-files fix): `pb uninstall` must exit 0, list each top-most planted entry in `left_in_place`,
# leave the files byte-identical and the link a link to an intact outside directory, and remove everything else.
PLANT = r'''python3 - <<'PY'
import hashlib, json, os, pathlib
home = pathlib.Path(os.environ['HOME']); run = os.environ.get('XDG_RUNTIME_DIR', '')
roots = [home / '.config/paperboat', home / '.local/state/paperboat', home / '.local/state/paperboat/runtime', home / '.cache/paperboat']
if run:
    roots.append(pathlib.Path(run) / 'paperboat')
outside = home / 'foreign-outside'
outside.mkdir(exist_ok=True)
(outside / 'sentinel.txt').write_text('sentinel')
manifest = {'planted': [], 'files': {}, 'roots': [], 'sentinel': str(outside / 'sentinel.txt'), 'outside': str(outside)}
for root in roots:
    if not root.is_dir():
        continue
    (root / 'my-secret.key').write_bytes(os.urandom(64))
    (root / 'my-dir').mkdir(exist_ok=True)
    (root / 'my-dir/a.txt').write_text('a ' + root.name)
    (root / 'my-link').symlink_to(outside)
    manifest['roots'].append(str(root))
    manifest['planted'] += [str(root / n) for n in ('my-secret.key', 'my-dir', 'my-link')]
    for p in (root / 'my-secret.key', root / 'my-dir/a.txt'):
        manifest['files'][str(p)] = hashlib.sha256(p.read_bytes()).hexdigest()
json.dump(manifest, open(home / 'foreign-manifest.json', 'w'))
print('PLANTED', len(manifest['planted']), 'in', len(manifest['roots']), 'directories')
PY
'''
JUDGE = r'''python3 - <<'PY'
import hashlib, json, os, pathlib
m = json.load(open(pathlib.Path(os.environ['HOME']) / 'foreign-manifest.json'))
bad = []
for path, digest in m['files'].items():
    p = pathlib.Path(path)
    if not p.is_file() or hashlib.sha256(p.read_bytes()).hexdigest() != digest:
        bad.append('changed or gone: ' + path)
for path in m['planted']:
    p = pathlib.Path(path)
    if not os.path.lexists(path):
        bad.append('gone: ' + path)
    elif p.name == 'my-link' and not (p.is_symlink() and os.path.realpath(p) == os.path.realpath(m['outside'])):
        bad.append('link no longer points outside: ' + path)
if pathlib.Path(m['sentinel']).read_text() != 'sentinel':
    bad.append('the directory a planted link points to was changed')
planted = [pathlib.Path(p) for p in m['planted']]
for root in m['roots']:
    for here, dirs, files in os.walk(root):
        for name in dirs + files:
            p = pathlib.Path(here) / name
            keep = any(p == q or q in p.parents or p in q.parents for q in planted)
            if not keep:
                bad.append('not removed: ' + str(p))
print('FOREIGN_OK' if not bad else 'FOREIGN_FAIL ' + json.dumps(bad[:12]))
PY
'''
ACCOUNTS = "getent passwd | cut -d: -f1; echo --; getent group | cut -d: -f1"


def redact(text):
    """No enrollment token in anything printed: the PB_TOKEN value and any 26-character token."""
    text = re.sub(r"PB_TOKEN=['\\]*[A-Za-z0-9]+['\\]*", 'PB_TOKEN=<redacted>', str(text))
    return re.sub(r'\b[0-9A-Z]{26}\b', '<token>', text)


def run_ssh(host, command, stdin=None, timeout=300):
    argv = ['bash', '-c', command] if host == 'local' else ['ssh', '-o', 'BatchMode=yes', host, command]
    try:
        done = subprocess.run(argv, input=stdin, capture_output=True, text=True, timeout=timeout)
    except subprocess.TimeoutExpired:
        return 124, 'timed out after %ss' % timeout
    return done.returncode, done.stdout + done.stderr


def stage(binary, host, dest):
    return subprocess.run(['bash', '-c', '. "$0/stage_binary.sh"; stage_binary "$1" "$2" "$3"', str(HERE), binary, host, dest]).returncode == 0


# What a leftover path tells about its owner: kept as plain stat/ls output on stderr (names, times, owners, never contents).
TRIAGE = r'''
for p in "$@"; do
  echo "== $p"; stat -c 'owner=%U:%G mode=%a size=%s birth=%w mtime=%y ctime=%z' "$p" 2>&1
  ls -laR --time-style=full-iso "$p" 2>&1 | head -40
done
echo "== processes"; ps -eo pid=,user=,lstart=,args= | grep -iE 'paperboat|(^| )pb( |$)' | grep -v grep | cut -c1-200
echo "== sessions"; loginctl list-sessions --no-legend 2>&1 | head; systemctl is-active user@1000.service 2>&1
'''


class Check:
    def __init__(self, host, binary, keep=False, foreign=False):
        self.host, self.binary, self.keep, self.foreign, self.window = host, binary, keep, foreign, '?'
        self.planted = []
        self.ct = 'test-pbu1-%d' % int(time.time())
        self.staged = '/tmp/%s.pb' % self.ct
        self.leftovers, self.machine_ids, self.before, self.reinstall, self.digest = [], [], {}, 'not run', ''

    def ssh(self, command, **kwargs):
        return run_ssh(self.host, command, **kwargs)

    def exec(self, script, user=True, stdin=None, env=None, timeout=300):
        flags = USER_EXEC if user else ''
        flags += ''.join(' -e ' + shlex.quote(k + '=' + v) for k, v in (env or {}).items())
        flags += ' -i' if stdin is not None else ''
        return self.ssh('%s exec %s %s sh -c %s' % (DOCKER, flags, self.ct, shlex.quote(script)), stdin=stdin, timeout=timeout)

    def step(self, name, work):
        """Run one stage; its failure becomes a leftover entry, never an early exit. True when it passed."""
        try:
            problem = work()
        except Exception as error:  # noqa: BLE001 - every stage is reported, none aborts the run
            problem = '%s: %s' % (type(error).__name__, error)
        if problem:
            self.leftovers.append(redact('%s: %s' % (name, problem)))
        return not problem

    def start(self):
        d, ct = DOCKER, self.ct
        code, out = self.ssh(
            f"{d} rm -f {ct} >/dev/null 2>&1; {d} run -d --name {ct} --hostname {ct} --privileged --dns-option single-request "
            f"--cgroupns=host -v /sys/fs/cgroup:/sys/fs/cgroup:rw --tmpfs /run --tmpfs /run/lock {CT_IMAGE} >/dev/null && "
            f"for i in $(seq 30); do {d} exec {ct} systemctl is-system-running 2>/dev/null | grep -qE 'running|degraded' && break; sleep 1; done; "
            f"{d} exec {ct} loginctl enable-linger {CT_USER} && {d} exec {ct} systemctl start user@{CT_UID}.service")
        return None if code == 0 else 'container did not start: ' + out[-200:]

    def pair(self, alias):
        """fresh_pair_lib.sh pair_user: install BINARY as the container user and pair it as ALIAS; one MACHINE_ID= line out."""
        shim = 'sudo() { shift; "$@"; }\n' if DOCKER == 'docker' else ''
        mint = 'FRESH_MINT=%s\n' % shlex.quote(os.environ['FRESH_MINT']) if os.environ.get('FRESH_MINT') else ''
        # fresh_pair_lib.sh refuses to run without these (smoke's other fresh checks send ct_env_remote's output the same way)
        env = 'export CT_IMAGE=%s CT_USER=%s CT_UID=%s CT_DOCKER=%s CT_HOME=%s CT_RUNDIR=%s\n' % tuple(
            shlex.quote(str(value)) for value in (CT_IMAGE, CT_USER, CT_UID, DOCKER, CT_HOME, CT_RUNDIR))
        script = 'set -euo pipefail\n%sFRESH_BINARY=%s\n%s%s%s\npair_user %s %s %s %s\n' % (
            env, shlex.quote(self.staged), mint, shim, (HERE / 'fresh_pair_lib.sh').read_text(), self.ct, CT_USER, CT_UID, alias)
        code, out = self.ssh('bash -s', stdin=script, timeout=600)
        found = re.findall(r'^MACHINE_ID=(machine_[0-9a-f-]+)$', out, re.M)
        if found:
            self.machine_ids.append(found[-1])
        return None if code == 0 and found else 'install/pair failed: ' + out[-300:]

    def inventory(self, inbox):
        code, out = self.exec(f'python3 -I /root/uninstall_inventory.py --user {CT_USER} --inbox "$INBOX"', user=False, env={'INBOX': inbox}, timeout=120)
        try:
            return json.loads(out.strip().splitlines()[-1])
        except (ValueError, IndexError):
            return {'status': 'FAIL', 'reason': 'inventory returned no receipt: ' + out[-200:]}

    def accounts(self):
        code, out = self.exec(ACCOUNTS, user=False)
        return set(out.split()) if code == 0 else None

    mint = os.environ.get('FRESH_MINT') or '$HOME/.local/bin/pb'

    def machine_listed(self, machine_id):
        code, out = self.ssh(f'{self.mint} machine list --all --json', timeout=120)
        try:
            data = json.loads(out)
            data = data.get('data', data)
            return next((m for m in data['machines'] if m['id'] == machine_id), None)
        except (ValueError, KeyError, TypeError):
            raise RuntimeError('machine list gave no usable answer: ' + out[-200:])

    def phase_uninstall(self, alias):
        names = self.accounts()  # before the install: whatever account or group appears by the end of the uninstall is the installer's
        if not self.step('install+pair', lambda: self.pair(alias)):
            return
        machine_id = self.machine_ids[0]
        inbox = ''

        def prepare():
            nonlocal inbox
            code, out = self.exec('python3 -c "import json;print(json.load(open(\'%s\'))[\'inbox_path\'])"' % REGISTRATION)
            inbox = out.strip().splitlines()[-1] if code == 0 and out.strip() else ''
            if not inbox.startswith('/'):
                return 'no Inbox path in the machine registration: ' + out[-200:]
            code, out = self.exec('mkdir -p "$INBOX" && head -c 64 /dev/urandom > "$INBOX/%s" && sha256sum < "$INBOX/%s"' % (SENTINEL, SENTINEL), env={'INBOX': inbox})
            self.digest = out.split()[0] if code == 0 and out.split() else ''
            return None if self.digest else 'could not write the Inbox sentinel: ' + out[-200:]
        if not self.step('inbox', prepare):
            return
        self.step('stage-inventory', lambda: None if self.ssh(f"cat | {DOCKER} exec -i {self.ct} sh -c 'cat > /root/uninstall_inventory.py'",
                                                           stdin=(HERE / 'uninstall_inventory.py').read_text())[0] == 0 else 'could not copy uninstall_inventory.py')

        def positive_control():
            receipt = self.inventory(inbox)
            self.before = receipt.get('leftovers', {})
            return None if receipt.get('status') == 'FAIL' and receipt.get('total', 0) >= 1 else 'inventory saw nothing of the install: ' + json.dumps(receipt)[:200]
        self.step('pre-uninstall-inventory', positive_control)
        if self.foreign:
            def plant():
                code, out = self.exec(PLANT)
                found = re.search(r'PLANTED (\d+) in (\d+) directories', out)
                return None if code == 0 and found and int(found.group(2)) >= 2 else 'could not plant foreign files: ' + out[-300:]
            if not self.step('plant-foreign-files', plant):
                return
        uninstall = ("%s uninstall --confirmation 'UNINSTALL PAPERBOAT' --hostname \"$(hostname)\" --json" % PB)
        began = self.exec('date +%T.%N', user=False)[1].strip()
        code, out = self.exec(uninstall, timeout=600)
        self.window = '%s .. %s' % (began, self.exec('date +%T.%N', user=False)[1].strip())
        self.step('pb uninstall', lambda: self.check_uninstall_result(code, out))
        if self.foreign:
            self.step('foreign-files', lambda: self.check_foreign(out))
            self.step('server-record', lambda: self.record_problem(machine_id))
        else:
            self.check_leftovers(inbox, machine_id, names)
        self.step('reinstall', lambda: self.phase_reinstall(alias + '-again'))

    @staticmethod
    def check_uninstall_result(code, out):
        try:
            result = json.loads(out.strip().splitlines()[-1])
            result = result.get('data', result)  # pb --json wraps its result: {"ok":true,"data":{...}}
        except (ValueError, IndexError, AttributeError):
            result = {}
        if code != 0 or result.get('uninstalled') is not True:
            return 'exit %s: %s' % (code, out[-300:])
        if result.get('inbox_preserved') is not True:
            return 'did not report the Inbox preserved'
        if result.get('server_record_removed') is False:
            return 'server record not removed: ' + str(result.get('server_record_notice', ''))[:200]

    def check_foreign(self, uninstall_out):
        """Exit 0 and every planted top-most entry named in left_in_place (checked by check_uninstall_result's caller), the
        planted entries untouched on disk and nothing else of Paperboat's left in those directories."""
        code, manifest = self.exec('cat "$HOME/foreign-manifest.json"')
        try:
            planted = json.loads(manifest)['planted']
            result = json.loads(uninstall_out.strip().splitlines()[-1])
            listed = set(result.get('data', result).get('left_in_place') or [])
        except (ValueError, KeyError, IndexError, AttributeError):
            return 'could not read the manifest or the uninstall receipt: ' + uninstall_out[-200:]
        missing = [p for p in planted if p not in listed]
        if missing:
            return 'left_in_place does not list %d planted entries, e.g. %s' % (len(missing), missing[0])
        code, out = self.exec(JUDGE)
        return None if 'FOREIGN_OK' in out else 'on disk: ' + out.strip()[-400:]

    def check_leftovers(self, inbox, machine_id, names_before):
        receipt = self.inventory(inbox)
        if receipt.get('status') != 'PASS':
            self.leftovers.extend('inventory:%s=%s' % kv for kv in sorted(receipt.get('leftovers', {}).items()))
            self.leftovers.extend('file:' + path for path in receipt.get('file_paths', []))
            if receipt.get('reason'):
                self.leftovers.append('inventory: ' + str(receipt['reason'])[:200])
        code, out = self.exec(SCAN, user=False, env={'INBOX': inbox}, timeout=180)
        if code != 0 and 'LEFT\t' not in out:
            self.leftovers.append('scan: did not run: ' + out[-200:])
        found = [tuple(line.split('\t')[1:3]) for line in out.splitlines() if line.startswith('LEFT\t') and line.count('\t') >= 2]
        self.leftovers.extend('%s:%s' % kind_path for kind_path in found)
        self.triage([path for kind, path in found if path.startswith('/')] + [p for p in receipt.get('file_paths', []) if p.startswith('/')])
        after = self.accounts()
        if names_before is not None and after is not None:
            self.leftovers.extend('account:' + name for name in sorted(after - names_before))
        elif names_before is None or after is None:
            self.leftovers.append('accounts: could not be listed')
        code, out = self.exec('sha256sum < "$INBOX/%s"' % SENTINEL, env={'INBOX': inbox})
        if code != 0 or out.split()[:1] != [self.digest]:
            self.leftovers.append('inbox: the sentinel file did not survive unchanged')
        self.step('server-record', lambda: self.record_problem(machine_id))

    def triage(self, paths):
        """Before the reinstall recreates anything: owner, times and the live processes of every leftover path, on stderr."""
        if not paths:
            return
        quoted = ' '.join(shlex.quote(p) for p in sorted(set(paths)))
        code, out = self.ssh('%s exec %s sh -c %s _ %s' % (DOCKER, self.ct, shlex.quote(TRIAGE), quoted), timeout=60)
        print('leftover triage (uninstall window %s):\n%s' % (self.window, redact(out)), file=sys.stderr, flush=True)

    def record_problem(self, machine_id):
        entry = self.machine_listed(machine_id)
        if entry and entry.get('state') != 'revoked' and not entry.get('revoked_at'):
            return 'machine %s is still listed (state %s)' % (machine_id, entry.get('state'))

    def phase_reinstall(self, alias):
        problem = self.pair(alias)
        if problem:
            return problem
        deadline = time.monotonic() + 120
        while True:
            code, out = self.exec(PB + ' doctor --json', timeout=90)
            try:
                healthy = json.loads(out).get('overall') == 'healthy'
            except ValueError:
                healthy = False
            if healthy:
                self.reinstall = 'doctor healthy'
                return None
            if time.monotonic() > deadline:
                self.reinstall = 'doctor unhealthy'
                return 'doctor was not healthy within 120 s after the reinstall'
            time.sleep(5)

    def revoke(self, machine_id):
        """Exact id, the way a user does (preview, then the printed confirmation); then the record must be gone or revoked."""
        if self.machine_listed(machine_id) is None:
            return None  # pb uninstall already removed the record: nothing to revoke
        code, out = self.ssh(f'{self.mint} machine revoke {machine_id} --json', timeout=120)
        token = re.search(r'"confirmation_token":\s*"([A-Z0-9]+)"', out)
        if token:
            code, out = self.ssh(f'{self.mint} machine revoke {machine_id} --json --confirm {token.group(1)}', timeout=120)
        if code != 0:
            return 'revoke of %s failed: %s' % (machine_id, out[-200:])
        return self.record_problem(machine_id)

    def run(self):
        try:
            if not self.step('staging', lambda: None if stage(self.binary, self.host, self.staged) else 'could not copy the build to ' + self.host):
                return
            if self.step('container', self.start):
                self.phase_uninstall(self.ct)
        finally:
            if self.keep:
                print('kept container %s on %s (machines %s); remove it and revoke them yourself' % (self.ct, self.host, ' '.join(self.machine_ids)), file=sys.stderr, flush=True)
                return
            if self.leftovers:  # the container's journal and every problem, kept private before the container goes
                folder = results_dir(__file__) / 'diagnostics'
                folder.mkdir(parents=True, exist_ok=True)
                _, journal = self.ssh(f'{DOCKER} exec {self.ct} journalctl --no-pager 2>&1 | tail -n 3000')
                kept = folder / ('uninstall-fresh-%s.log' % self.ct)
                kept.write_text(redact('\n'.join(self.leftovers) + '\n' + journal))
                kept.chmod(0o600)
                print('uninstall-fresh: journal and problems kept in %s' % kept, file=sys.stderr, flush=True)
            self.ssh(f'{DOCKER} rm -f {self.ct} >/dev/null 2>&1; rm -f {self.staged}')
            for machine_id in self.machine_ids:
                self.step('teardown', lambda: self.revoke(machine_id))

    def line(self):
        status = 'FAIL' if self.leftovers else 'PASS'
        return json.dumps({'check': 'uninstall-foreign-files' if self.foreign else 'uninstall-fresh', 'status': status, 'leftovers': self.leftovers,
                           'machine_id': self.machine_ids[0] if self.machine_ids else None, 'machine_ids': self.machine_ids,
                           'before': self.before, 'reinstall': self.reinstall, 'container': self.ct}), status


def main(argv):
    keep, foreign = '--keep' in argv, '--foreign' in argv
    argv = [a for a in argv if a not in ('--keep', '--foreign')]
    if len(argv) != 3:
        print(__doc__.splitlines()[0], file=sys.stderr)
        return 2
    check = Check(argv[1], argv[2], keep, foreign)
    check.run()
    line, status = check.line()
    print(redact(line), flush=True)
    return 0 if status == 'PASS' else 1


if __name__ == '__main__':
    sys.exit(main(sys.argv))
