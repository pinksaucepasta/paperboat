"""G-22: config sync applies a tracked file, lists a two-sided edit as one conflict, and resolve settles it; the device
smoke's config sync lifecycle (F11-01..04) and the console's GitHub connect refusals run on the same cell.

The repository is a bare Git repository on the machine itself (`pb config repository connect <path>`), so a fresh
account needs no Git provider. The lifecycle runs last: it unassigns the machine at its end."""
import json

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g22, smokerun, teams
from e2e.suites.golden import common

SYNC_BOUND = 240  # the worker's own cadence; the old check's bound
TRACKED = 'cfg/value.txt'
PACKAGES = {P.DEBIAN: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && apt-get -qq install -y '
                      '--no-install-recommends git >/dev/null',
            P.UBUNTU: 'export DEBIAN_FRONTEND=noninteractive; apt-get -qq update && apt-get -qq install -y '
                      '--no-install-recommends git >/dev/null',
            P.ALPINE: 'apk add --no-progress -q git'}
GIT = 'git -c user.email=golden@invalid.example -c user.name=golden -c init.defaultBranch=main'


class Repository:
    """The bare repository on the device, edited through throwaway clones."""

    def __init__(self, machine, folder):
        self.machine = machine
        self.bare = machine.path(folder, 'config.git')
        self.work = machine.path(folder, 'scratch')

    def create(self, content):
        q = common.quoted(self.machine, self.bare)
        self.machine.sh(f'{GIT} init -q --bare -b main {q}', timeout=90).ok()
        self.commit(content)

    def commit(self, content):
        machine = self.machine
        bare, work = (common.quoted(machine, path) for path in (self.bare, self.work))
        if machine.is_windows:
            machine.sh(f'Remove-Item -Recurse -Force {work} -ErrorAction SilentlyContinue; '
                       f'{GIT} clone -q {bare} {work}; Set-Location {work}; {GIT} checkout -q -B main; '
                       'New-Item -ItemType Directory -Force cfg | Out-Null', timeout=90)
            machine.write(machine.path(self.work, 'cfg', 'value.txt'), content.encode())
            machine.sh(f'Set-Location {work}; {GIT} add -A; {GIT} commit -q --allow-empty -m edit; '
                       f'{GIT} push -q origin main', timeout=90).ok()
            return
        machine.sh(f'rm -rf {work} && {GIT} clone -q {bare} {work} && cd {work} && {GIT} checkout -q -B main && '
                   'mkdir -p cfg', timeout=90).ok()
        machine.write(machine.path(self.work, 'cfg', 'value.txt'), content.encode())
        machine.sh(f'cd {work} && {GIT} add -A && {GIT} commit -q --allow-empty -m edit && {GIT} push -q origin main',
                   timeout=90).ok()

    def value(self):
        result = self.machine.sh(f'{GIT} --git-dir {common.quoted(self.machine, self.bare)} show main:{TRACKED}',
                                 timeout=60)
        return result.stdout.replace('\r\n', '\n') if result.code == 0 else None


def worker(t, machine, action):
    """Stop or start only the config sync worker, so both sides can be edited while nothing reconciles."""
    if machine.platform in P.CONTAINERS:
        getattr(machine, f'daemon_{action}')()
        return
    if machine.platform == P.LINUX:
        machine.sh(f'systemctl --user {action} paperboat-runtime-config.service', timeout=90).ok()
    elif machine.platform == P.MACOS:
        label = 'com.pinksaucepasta.paperboat.runtime-config'
        script = (f'launchctl bootout "gui/$(id -u)/{label}"; for i in $(seq 50); do '
                  f'launchctl print "gui/$(id -u)/{label}" >/dev/null 2>&1 || exit 0; sleep 0.2; done; exit 1'
                  if action == 'stop' else
                  f'for i in $(seq 25); do launchctl bootstrap "gui/$(id -u)" '
                  f'"$HOME/Library/LaunchAgents/{label}.plist" && exit 0; sleep 0.4; done; exit 1')
        machine.sh(script, timeout=90).ok()
    else:
        verb = 'Stop-Service -Force' if action == 'stop' else 'Start-Service'
        machine.sh(f"$s = @(Get-Service 'PaperboatRuntimeConfig*'); if ($s.Count -eq 0) {{ exit 1 }}; $s | {verb}",
                   timeout=120).ok()


def mask_worker(t, machine):
    """Block the worker's unit before apply installs it.

    The unit only exists once apply installs it, so a stop before apply fails
    inside the sabotage command itself (there is nothing to stop), and a stop
    after apply loses to the worker's first sync. A non-regular file at the
    definition path is deterministic instead: the installer refuses it, apply
    fails with the worker unable to start, and nothing is ever written.
    """
    if machine.platform in P.CONTAINERS:  # the worker is the foreground daemon: with it stopped nothing can be written
        t.cleanup(machine.daemon_start, 'start the daemon again')
        machine.daemon_stop()
        return
    if machine.platform == P.LINUX:
        block = 'systemctl --user mask paperboat-runtime-config.service'
        undo = 'systemctl --user unmask paperboat-runtime-config.service'
    elif machine.platform == P.MACOS:
        plist = '~/Library/LaunchAgents/com.pinksaucepasta.paperboat.runtime-config.plist'
        block = f'mkdir -p ~/Library/LaunchAgents && ln -sf /dev/null {plist}'
        undo = f'test ! -L {plist} || rm -f {plist}'
    else:
        path = 'C:\\ProgramData\\Paperboat\\services\\PaperboatRuntimeConfig.json'
        block = f"New-Item -ItemType Directory -Force -Path '{path}' | Out-Null"
        undo = f"if (Test-Path -PathType Container '{path}') {{ Remove-Item -Force '{path}' }}"
    # pool machines are reused: the block must not outlive the cell (registered first, so a half-done block is undone too)
    t.cleanup(lambda: machine.sh(undo, timeout=90).ok(), 'remove the config worker block')
    machine.sh(block, timeout=90).ok()


def apply(t, machine):
    """`pb config sync apply` with its confirmation step."""
    first = machine.pb('config', 'sync', 'apply', '--json', timeout=120)
    answer = common.payload(common.document(first.stdout or first.stderr))
    token = answer.get('confirmation_token')
    t.check(token, f'config sync apply gave no confirmation step: exit {first.code} {first.stdout[-600:]}')
    return common.pb_json(t, machine, 'config', 'sync', 'apply', '--confirm', token, '--json', timeout=180)


@golden('G-22', title='pb config sync: init, apply, conflicts, resolve, in sync; lifecycle smoke; GitHub connect refusals',
        platforms=P.HOSTS,
        asserts=['`pb config sync init` creates the machine file; after tracking a file, `pb config sync apply` '
                 'writes the repository content to the machine',
                 'edits on both sides are exactly one conflict; list and show name the file',
                 'the user edits the file and `pb config conflict resolve --keep machine` clears the conflict; both '
                 'sides carry the edit',
                 '`pb config status` reports the machine healthy (in sync)',
                 'the config sync lifecycle smoke passes every F11-01..04 check: repositories over local, HTTP and SSH, '
                 'credentials, both-way sync, review then approve, conflicts resolved both ways, force, unassign, team '
                 'default refusal',
                 'console Config sync: GitHub shows not connected, Connect GitHub asks GitHub for a fresh state, GitHub '
                 'accepts the app, and a forged /github/connect link or /github/callback code is refused with nothing '
                 'connected'],
        timeout=3600, needs=['account', 'devices:1', 'browser', 'team'],
        breaks={'worker-stopped': 'the config sync worker cannot start: its unit definition is masked before apply, '
                                   'so nothing can be written'})
def run(t):
    account = t.account()
    session = t.browser(account, 'console')  # before the machine: on macOS and Windows that host is claimed last
    session.prepare('chromium')  # console_github.mjs imports the pinned Playwright, which a driver run would install
    machine = common.single(t, account)
    with t.setup('git and a bare repository on the machine'):
        if machine.platform in PACKAGES:
            machine.sh(PACKAGES[machine.platform], timeout=600).ok()
        folder = machine.workdir
        repository = Repository(machine, folder)
        repository.create('seed from repository\n')
        managed = machine.path(folder, 'managed.txt')

    def read():
        return machine.read(managed).decode().replace('\r\n', '\n') if machine.exists(managed) else None

    def environment():
        value = common.pb_json(t, machine, 'config', 'status', '--json', timeout=90)
        mine = [item for item in value['environments'] if item.get('alias') == machine.name]
        assert len(mine) == 1, f'config status lists this machine {len(mine)} times'
        return mine[0]

    def healthy():
        state = environment()
        assert state.get('state') == 'healthy', f'state {state.get("state")} {state.get("error_code")}'
        return True

    with t.step('pb config repository connect and config sync init'):
        connected = common.pb_json(t, machine, 'config', 'repository', 'connect', repository.bare, '--name',
                                   t.unique('cfg'), '--json', timeout=120)
        repository_id = connected['repository']['id']
        common.pb_json(t, machine, 'config', 'sync', 'init', '--json', timeout=60)
        located = machine.pb('config', 'sync', 'path', '--json', timeout=60)
        t.equal(located.code, 0, 'pb config sync path exit')
        value = common.payload(common.document(located.stdout))
        machine_file = value.get('path') if isinstance(value, dict) else None
        t.check(machine_file and machine.exists(machine_file), f'config sync init left no machine file: {value}')

    with t.step('pb config sync apply writes the tracked file'):
        machine.write(machine_file, json.dumps({
            'version': 1, 'enabled': True, 'automatic_updates': True, 'mode': 'bidirectional',
            'pull': {'repository_id': repository_id}, 'push': {'repository_id': repository_id},
            'paths': {TRACKED: {'local_path': managed, 'kind': 'file'}}}).encode())
        if t.broken('worker-stopped'):
            mask_worker(t, machine)
        apply(t, machine)
        t.wait_until(lambda: read() == 'seed from repository\n', SYNC_BOUND,
                     'the repository content to reach the machine', interval=4)
        t.wait_until(healthy, SYNC_BOUND, 'config status healthy', interval=4)

    def conflicts():
        value = common.pb_json(t, machine, 'config', 'conflict', 'list', '--json', timeout=90)
        return [item for item in value.get('conflicts') or [] if item.get('environment_name') == machine.name]

    def make_conflict(machine_text, repository_text):
        """Both sides change while nothing reconciles; returns the one conflict's path."""
        worker(t, machine, 'stop')
        machine.write(managed, machine_text.encode())
        repository.commit(repository_text)
        worker(t, machine, 'start')
        listed = t.wait_until(conflicts, SYNC_BOUND, 'the conflict to be listed', interval=4)
        t.equal(len(listed), 1, 'conflicts listed')
        t.equal(read(), machine_text, 'the machine file while the conflict is open')
        t.equal(repository.value(), repository_text, 'the repository while the conflict is open')
        return listed[0]['conflict']['path']

    def listed_file():
        return conflicts()[0]['conflict']['path']

    with t.step('edits on both sides are one conflict naming the file'):
        path = make_conflict('edited on the machine\n', 'edited in the repository\n')
        t.check(TRACKED in (path, listed_file()), f'the conflict does not name the tracked file: {path}')
        shown = common.pb_json(t, machine, 'config', 'conflict', 'show', machine.name, path, '--json', timeout=90)
        t.equal(shown['conflict']['path'], path, 'conflict show names the file')

    with t.step('the user edits the file and pb config conflict resolve clears the conflict'):
        merged = 'merged by the user\n'
        machine.write(managed, merged.encode())
        resolved = common.pb_json(t, machine, 'config', 'conflict', 'resolve', machine.name, path, '--keep',
                                  'machine', '--json', timeout=90)
        t.equal(resolved.get('outcome'), 'queued', 'resolve outcome')
        t.wait_until(lambda: not conflicts(), SYNC_BOUND, 'the conflict to leave the list', interval=4)
        t.wait_until(lambda: read() == merged and repository.value() == merged, SYNC_BOUND,
                     "both sides to carry the user's edit", interval=4)

    with t.step('config sync status is in sync'):
        t.wait_until(healthy, SYNC_BOUND, 'config status healthy', interval=4)

    # the console check first: it changes nothing on the machine
    checks = []
    with t.step('console GitHub connect check runs to its end', independent=True):
        checks = smoke_g22.github_connect(t, session)
    for passed, what, detail in checks:
        with t.step(f'console GitHub: {what}', independent=True):
            t.check(passed, f'{what}: {detail}')

    # LAST: the lifecycle unassigns the machine and deletes the repositories it connected
    with t.setup('the account has a team for the team default check'):
        if not common.pb_json(t, machine, 'team', 'list', '--json'):
            teams.create(t, account)
    receipt = {}  # a failed smoke leaves no receipt: its checks then fail one by one, not as a NameError
    with t.step('config sync lifecycle smoke runs to its end'):
        directory = smokerun.stage(machine, 'config_sync_lifecycle')
        receipt = smokerun.run(t, machine, directory, 'config_sync_lifecycle', [machine.name],
                               'config-sync-lifecycle', smoke_g22.LIFECYCLE_SECONDS)
    results = receipt.get('results') or {}
    for name in smoke_g22.LIFECYCLE_CHECKS:
        with t.step(name, independent=True):
            t.equal(results.get(name), 'PASS', f'{name} outcome')
