"""G-33: what a person at a Mac or Windows terminal gets: the published one-liner typed into a fresh login shell, the
browser approval it ends in, and then `pb` by name in the next shell. Nothing is added that a person does not have: no
token, no environment, no path to pb, no sudo without a password.

E2E_G33_INSTALL picks the installer:
  published (default)  E2E_INSTALL_URL (the one-liner as published), which installs the latest GitHub release
  build                the build under test (E2E_BUILD_SHA) with that commit's cli/tools/install.sh (macOS) or
                       install.ps1 (Windows), served from the machine itself. Only where it downloads from is changed
                       (point_at, point_at_ps1).
"""
import base64
import json
import os
from pathlib import Path
import re
import secrets
import shlex
import subprocess
import tempfile
import time

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, devices, macsudo, removal_logs, uninstall, uninstall_inbox, windows_openssh
from e2e.platforms import terminal as T
from e2e.platforms.base import GONE_BY
from e2e.platforms.linux import stage
from e2e.platforms.windows import EXE as WINDOWS_PB_EXE
from e2e.platforms.windows import HELPER_LIMIT, STATUS_PATH, STATUS_SCHEMA, ps_quote

INSTALL_MODES = ('published', 'build')
FAKE_RELEASE = '2099.01.01.1'  # the shape the installer demands; no real release has it
QUIET = 10  # seconds a person may see nothing new while installing and pairing
SILENCE = 12  # what the silent-gap sabotage adds
INSTALL_BOUND = 900
UNINSTALL = 'uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)" --json'
# Windows `pb uninstall` run from a process inside the install root: the helper must wait for that parent (in
# addition to the uninstall process itself) before it removes anything (installedWindowsParentPID,
# cli/cmd/pb/uninstall_product_windows.go). The parent here is a copy of cmd.exe under the install root, named so
# the harness's own purge (which kills paperboat* processes) still ends it if this cell dies holding it.
PARENT_EXE = r'C:\Program Files\Paperboat\paperboat-uninstall-parent.exe'
PARENT_HANDOFF_BOUND = 120  # the product's startup acknowledgement is 30 s (command_timings.go windowsHandoff)
PARENT_HOLD = 20  # seconds the parent is held after that acknowledgement: the CLI has exited by then, so a helper
# that does not wait for the parent has long left waiting_for_parent, while the product's plan allows 10 minutes
PARENT_DONE_BOUND = 120
SIGNED_IN = re.compile(r'(?m)Signed in as ')
MAC_PROMPT = r'[%$#] $'
WINDOWS_PROMPT = r'PS [A-Za-z]:\\[^\r\n]*> ?'
# Typed on a line of its own: a throw drops the rest of the line it happens on. $? is the previous line's.
WINDOWS_STATUS = '$ok=$?; "PBE2E-END-$([int](-not $ok))"'


def install_mode():
    mode = os.environ.get('E2E_G33_INSTALL', '').strip() or 'published'
    if mode not in INSTALL_MODES:
        raise V.SetupError(f'E2E_G33_INSTALL={mode[:40]!r}: it is {" or ".join(INSTALL_MODES)}')
    return mode


def note_published(t, url):
    """What the one-liner installs today, for the record; the install itself does not depend on reading it."""
    try:
        latest = build.latest_release()
    except (V.SetupError, OSError, subprocess.TimeoutExpired) as problem:  # no gh here, or it cannot say
        latest = f'(not read: {str(problem)[:120]})'
    t.note('install', f'published: {url}, latest release {latest}')


def point_at(script, release_dir, allowed_signers):
    """`script` (cli/tools/install.sh) downloading from `release_dir` on the same machine: the address, the protocol
    curl may use for it, the version (there is no GitHub to ask for the latest) and the key that signed what is there.
    Each line must be found exactly once, so a changed installer fails here instead of reaching the real release."""
    changes = [
        (r"(?m)^allowed_signers='paperboat-release .*'$", f"allowed_signers='{allowed_signers}'"),
        (re.escape('requested_version=${PB_VERSION:-latest}'), 'requested_version=${PB_VERSION:-' + FAKE_RELEASE + '}'),
        (re.escape('release_url="https://github.com/$repository/releases/download/$version"'),
         f'release_url="file://{release_dir}"'),
        (re.escape("""--proto '=https' --proto-redir '=https' "$1" -o "$4\""""),
         """--proto '=file' --proto-redir '=file' "$1" -o "$4\""""),
    ]
    return changed_once('install.sh', script, changes)


def changed_once(name, script, changes):
    for pattern, replacement in changes:
        script, found = re.subn(pattern, lambda _: replacement, script)
        if found != 1:
            raise V.SetupError(f'{name}: {pattern!r} is there {found} times, want once')
    return script


def point_at_ps1(script, release_dir, allowed_signers):
    """The same for cli/tools/install.ps1, whose downloads become copies from `release_dir` on the same machine."""
    return changed_once('install.ps1', script, [
        (r"(?m)^\$allowedSigners = 'paperboat-release .*'$", f"$allowedSigners = '{allowed_signers}'"),
        (re.escape("else { 'latest' }"), "else { '" + FAKE_RELEASE + "' }"),
        (re.escape('$releaseUrl = "https://github.com/$repository/releases/download/$version"'),
         f'$releaseUrl = {ps_quote(release_dir)}'),
        (re.escape("if ($Url -notmatch '^https://') { Fail 'downloads require HTTPS.' }"),
         "if ($Url -match '://') { Fail 'pbe2e: only the served test release is downloaded.' }"),
        (re.escape('Invoke-WebRequest -UseBasicParsing -Uri $Url -OutFile $Output -TimeoutSec $TimeoutSeconds '
                   '-MaximumRedirection 5'), 'Copy-Item -LiteralPath $Url -Destination $Output'),
    ])


def signed_release(version, asset, digest):
    """-> (SHA256SUMS, its signature, the allowed_signers line) under a key made for this cell and then thrown away."""
    sums = f'# paperboat-release {version}\n{digest}  {asset}\n'
    with tempfile.TemporaryDirectory() as folder:
        key, listed = Path(folder, 'key'), Path(folder, 'SHA256SUMS')
        listed.write_text(sums)
        for command in (['ssh-keygen', '-q', '-t', 'ed25519', '-N', '', '-C', 'pbe2e', '-f', str(key)],
                        ['ssh-keygen', '-q', '-Y', 'sign', '-f', str(key), '-n', 'paperboat-release', str(listed)]):
            done = subprocess.run(command, capture_output=True, text=True, timeout=60, check=False,
                                  stdin=subprocess.DEVNULL)
            if done.returncode:
                raise V.SetupError(f'ssh-keygen could not sign the test release: {done.stderr[-400:]}')
        public = ' '.join(Path(f'{key}.pub').read_text().split()[:2])
        return sums, Path(f'{listed}.sig').read_text(), f'paperboat-release namespaces="paperboat-release" {public}'


def serve_build(t, device):
    """The build under test as a release in a directory of the Mac, with that commit's installer pointed at it.
    -> the installer's file:// address."""
    manifest = build.manifest()
    commit = build.info()['commit']
    source = Path(manifest).parent / 'pb-darwin-arm64'
    folder = f'/tmp/pbe2e-release-{secrets.token_hex(4)}'
    staged = f'/tmp/pb-new-{secrets.token_hex(4)}'
    t.cleanup(lambda: device.sh(f'rm -rf {folder} {staged}', timeout=60), 'remove the served test release')
    stage(source, device.host.alias, staged)
    sums, signature, signers = signed_release(FAKE_RELEASE, source.name, build.digest(source))
    script = point_at(build.git('show', f'{commit}:cli/tools/install.sh').stdout, folder, signers)
    device.sh(f'mkdir -m 755 {folder} && mv {staged} {folder}/{source.name}', timeout=60).ok()
    for name, content in (('SHA256SUMS', sums), ('SHA256SUMS.sig', signature), ('install.sh', script)):
        device.write(f'{folder}/{name}', content.encode())
    device.sh(f'chmod 644 {folder}/*', timeout=60).ok()
    t.note('install', f'build {commit} with its own install.sh, downloading from the Mac itself')
    return f'file://{folder}/install.sh'


def serve_windows_build(t, device):
    """The same on Windows: the release in a directory there, the installer on a web server on the machine's own
    loopback, so the one-liner keeps its shape. -> the installer's address."""
    manifest = build.manifest()
    commit = build.info()['commit']
    asset = 'pb-windows-amd64.exe'
    digest = build.digest(Path(manifest).parent / asset)
    sums, signature, signers = signed_release(FAKE_RELEASE, asset, digest)
    folder = device.path(device.workdir, f'release-{secrets.token_hex(4)}')
    script = point_at_ps1(build.git('show', f'{commit}:cli/tools/install.ps1').stdout, folder, signers)
    staged = device.stage_build(manifest)
    device.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(folder)} | Out-Null; Move-Item -Force -LiteralPath '
              f'{ps_quote(staged)} -Destination {ps_quote(device.path(folder, asset))}', timeout=120).ok()
    for name, content in (('SHA256SUMS', sums), ('SHA256SUMS.sig', signature)):
        device.write(device.path(folder, name), content.encode())
    t.note('install', f'build {commit} with its own install.ps1, downloading from the machine itself')
    return f'http://127.0.0.1:{device.serve_http(script)}'  # the device's cleanup stops it


class Person:
    """A new administrator of a wipeable golden Mac: their own home, a password only they and this cell know."""

    def __init__(self, t, device):
        self.t, self.device = t, device
        self.name = f'pbe2e{secrets.token_hex(3)}'
        self.home = f'/Users/{self.name}'
        self.password = t.secret(f'Aa1-{secrets.token_urlsafe(18)}')
        self.startup_before = None  # startup_state() before the install

    def create(self):
        """The password is typed at sysadminctl's own prompt: never on a command line, never in a file."""
        self.t.cleanup(self.remove, f'remove the throwaway user {self.name}')
        made = self.device.terminal(f'sudo -n /usr/sbin/sysadminctl -addUser {self.name} -fullName {self.name} '
                                            f'-shell /bin/zsh -home {self.home} -admin -password -')
        said = T.converse(made, 180, password=self.password, prompt=r'(?i)password[^:\r\n]*:', limit=2)
        made.wait(60)
        if not said['prompts']:  # or the user has some other password, and only the install would find out
            raise V.SetupError(f'sysadminctl asked for no password: {self.t.redact(str(made.screen()))[-600:]}')
        self.device.sh(f'id -u {self.name} && sudo -n createhomedir -c -u {self.name} >/dev/null 2>&1; '
                       f'sudo -n test -d {self.home}', timeout=180).ok()

    def shell(self):
        """A new terminal window of theirs: a login shell with the environment their account gives it, nothing else."""
        window = self.device.terminal('stty rows 50 cols 200; TERM=xterm-256color; export TERM; '
                                              f'exec sudo -n /usr/bin/su - {self.name}')
        T.wait_for(window, MAC_PROMPT, 60, 'a login shell prompt for the throwaway user')
        return window

    def remove(self):
        unruled = None
        try:
            macsudo.remove(self.device.sh, self.t.dir, self.name)
        except Exception as problem:  # the user goes whatever became of their rule
            unruled = problem
        done = self.device.sh(
            f'uid=$(id -u {self.name} 2>/dev/null); '
            f'[ -n "$uid" ] && {{ sudo -n launchctl bootout user/$uid 2>/dev/null; sudo -n pkill -9 -u $uid; }}; '
            f'sudo -n sysadminctl -deleteUser {self.name} >/dev/null 2>&1; '
            f'sudo -n dscl . -delete /Users/{self.name} >/dev/null 2>&1; sudo -n rm -rf {self.home}; '
            f'! dscl . -read /Users/{self.name} >/dev/null 2>&1 && ! sudo -n test -e {self.home}', timeout=180)
        if done.code:
            raise AssertionError(f'LEFT BEHIND: the throwaway user {self.name} was not removed: {done.output[-600:]}')
        if unruled:
            raise unruled

    # ---- what is left of pb once they uninstalled it
    def leftovers(self):
        found = self.device.sh(f'sudo -n env HOME={self.home} sh -c {shlex.quote(self.device.LEFTOVERS)}',
                               timeout=120).ok().stdout.split('\n')
        theirs = self.device.sh(f'sudo -n find {self.home} \\( -iname "*paperboat*" -o -name pb \\) -prune -print '
                                '2>/dev/null | head -n 50; true', timeout=120).ok().stdout.split('\n')
        # ~/Paperboat has its own rule (uninstall_inbox.py), judged from its contents before and after
        return [line.strip() for line in found if line.strip()] \
            + [f'in their home {line}' for line in theirs if line and line != f'{self.home}/Paperboat']

    def uninstall_check(self):
        """The existing uninstall rule, for this person: their own `pb uninstall`, password typed, nothing left. A check
        that cannot be made is never a pass."""
        try:
            self._uninstall_check()
        except Exception as problem:
            self.t.cleanup_unverified(uninstall.STEP, f'the throwaway user\'s uninstall check could not run: '
                                                      f'{type(problem).__name__}: {problem}'[:600])
        finally:  # after the check has judged what is left, and while their home is still there
            removal_logs.save_after(self.t, self.device)

    def save_logs(self):
        """Theirs is typed at their terminal, not run by the device driver, so pb's logs are saved from here."""
        removal_logs.save(self.t, self.device, "the throwaway user's own pb uninstall", force=True)

    def _uninstall_check(self):
        installed = '/usr/local/bin/pb'
        if self.device.sh(f'sudo -n test -e {installed}', timeout=60).code:
            self.save_logs()  # what a failed install left goes with the account
            return self.t.note('uninstall_not_checked_person', 'pb was never installed for the throwaway user')
        why = uninstall.not_wanted(self.t)
        inbox_before, unread = ({}, None) if why else uninstall.read_inbox(self.device, home=self.home)
        self.save_logs()
        window = self.shell()
        window.send(f'{installed} {UNINSTALL}; echo "PBE2E-END-$?"\r')
        said = T.converse(window, 420, password=self.password)
        screen = str(window.screen())
        output = self.t.redact(screen)
        window.kill()
        if why:  # a sabotage run or a SETUP-FAIL cell: uninstalled to leave the host clean, and not judged
            return self.t.note('uninstall_not_checked_person', why)
        time.sleep(GONE_BY)
        left = self.leftovers()
        if self.startup_before is not None:
            left += still_added(self.startup_before, startup_state(self.device, self.home))
        inbox_after, unread_after = uninstall.read_inbox(self.device, home=self.home)
        unread = unread or unread_after
        if not unread:
            kept = uninstall_inbox.said_kept([screen])
            uninstall.keep(self.t, 'inbox-person.log', uninstall_inbox.report(inbox_before, inbox_after, kept))
            left += uninstall_inbox.judge(inbox_before, inbox_after, kept)
        if said['code'] == 0 and not left:
            if unread:
                return self.t.cleanup_unverified(uninstall.STEP, unread)
            return self.t.note('uninstall_checked_person', 'clean')
        uninstall.keep(self.t, 'uninstall-person.log', f'{output[-20000:]}\nleft behind:\n' + '\n'.join(left))
        self.t.cleanup_failure(uninstall.STEP, f'pb uninstall by the throwaway user exited {said["code"]}: '
                                               f'{output[-600:]}; left behind: {left}')


def keep_terminal(t, name, window, start):
    uninstall.keep(t, name, T.timestamped(window.marks, window.output, start, t.redact) + '\n')


def type_line(window, line):
    """Type `line` (the one-liner carries, on the same line, a mark that says the shell is done with it).
    -> when it was typed."""
    start = time.monotonic()
    window.send(line + '\r')
    return start


def installer_error(screen):
    """The installer's own error: the line PowerShell prints above "At line:", else the last `pb ...:` complaint."""
    lines = [line.strip() for line in re.split(r'[\r\n]+', screen) if line.strip()]
    for index, line in enumerate(lines):
        if index and re.match(r'At line:\d+ char:\d+', line):
            return f'{lines[index - 1]} ({line})'
    return next((line for line in reversed(lines) if re.match(r'(pb installer|pb|Paperboat):', line)), '')


def judge_install(t, window, said, start, with_sudo):
    """The steps over what the person saw while the one-liner ran."""
    if with_sudo:
        with t.step('sudo asks for the password at the terminal', independent=True):
            t.check(said['prompts'] >= 1, 'no password was asked for: a person who may sudo only with a password would '
                                          f'have been asked. The screen ends:\n{t.redact(window.screen())[-1500:]}')
            t.check('Sorry, try again' not in window.screen(), 'sudo did not take the typed password')
    with t.step(f'install and pairing never show nothing new for more than {QUIET} s', independent=True):
        seconds, shown = T.longest_gap(window.marks, window.output, start, said['finished'])
        t.note('longest_quiet_seconds', round(seconds, 1))
        t.check(seconds <= QUIET, f'nothing new on the terminal for {seconds:.1f} s after: {t.redact(shown)[-300:]!r}')
    with t.step('the one-liner ends signed in through the browser approval'):
        screen = t.redact(window.screen())
        error = installer_error(screen) if said['code'] != 0 else ''
        why = f'the installer said: {error[:400]!r}. ' if error else ''
        t.check(said['approved'], f'{why}no approval link was shown. The screen ends:\n{screen[-2000:]}')
        t.equal(said['code'], 0, f'{why}the exit status of the one-liner. The screen ends:\n{screen[-2000:]}')
        t.check(SIGNED_IN.search(screen), f'pb login did not say it signed in:\n{screen[-2000:]}')


def judge_online(t, account):
    with t.step('the account lists the machine Online', independent=True):
        def online():
            listed = account.machines()
            assert any(item.get('online') is True for item in listed), \
                f'machines: {[(item.get("alias"), item.get("online"), item.get("state")) for item in listed]}'
            return True
        t.wait_until(online, devices.ONLINE_TIMEOUT, 'a machine of the account Online', interval=3)


def judge_new_shell(t, window, said):
    screen = t.redact(window.screen())
    seen = re.search(r'PBE2E-PATH=([^\r\n$%]+)[\r\n]', screen)
    t.equal(said['code'], 0, f'plain `pb status` in a new login shell failed; PATH there is '
                             f'{seen[1] if seen else "(not read)"}. The screen ends:\n{screen[-1500:]}')


# ---- what the install adds to PATH, found by comparing before and after, so no marker of the product's is relied on
STARTUP_FILES = ('.zshenv', '.zprofile', '.zshrc', '.zlogin', '.profile', '.bash_profile', '.bash_login', '.bashrc')
SYSTEM_FILES = ('/etc/zshenv', '/etc/zprofile', '/etc/zshrc', '/etc/zlogin', '/etc/profile', '/etc/bashrc',
                '/etc/paths', '/etc/paths.d/*', '/usr/local/bin/pb', '/opt/homebrew/bin/pb')
# one line per entry that exists: `link|file <base64 of its path> <base64 of its target or content>`
READ_STARTUP = ('for f in {paths}; do if sudo -n test -L "$f"; then k=link; c=$(sudo -n readlink "$f" | base64 | tr -d "\\n"); '
                'elif sudo -n test -f "$f"; then k=file; c=$(sudo -n cat "$f" | base64 | tr -d "\\n"); else continue; fi; '
                'echo "$k $(printf %s "$f" | base64 | tr -d "\\n") $c"; done')


def startup_state(device, home):
    """{path: (kind, content or link target)} of everything that can put a command on this user's shell PATH."""
    paths = ' '.join([f'{home}/{name}' for name in STARTUP_FILES] + list(SYSTEM_FILES))
    state = {}
    for line in device.sh(READ_STARTUP.format(paths=paths), timeout=90).ok().stdout.splitlines():
        words = line.split(' ')
        if len(words) == 3 and words[0] in ('link', 'file'):
            state[base64.b64decode(words[1]).decode()] = (words[0], base64.b64decode(words[2]))
    return state


def take_back(device, before, after):
    """Puts every startup file the install touched back to what it was. -> the paths changed."""
    changed = sorted(path for path in {*before, *after} if before.get(path) != after.get(path))
    for path in changed:
        quoted, was = shlex.quote(path), before.get(path)
        if was is None:
            script = f'sudo -n rm -f {quoted}'
        elif was[0] == 'link':
            script = f'sudo -n ln -sfn {shlex.quote(was[1].decode().strip())} {quoted}'
        else:  # written over the file that is there, so its owner and mode stay
            script = f'echo {base64.b64encode(was[1]).decode()} | base64 -d | sudo -n tee {quoted} >/dev/null'
        device.sh(script, timeout=60).ok()
    return changed


def still_added(before, now):
    """What uninstall had to take out again and did not, and what it took that was not pb's."""
    def lines(entry):
        return [line for line in entry[1].decode(errors='replace').splitlines() if line.strip()]
    problems = []
    for path in sorted({*before, *now}):
        was, left = before.get(path), now.get(path)
        if was == left:
            continue
        if left is not None and left[0] == 'link' and was is None:
            problems.append(f'{path}: the link the install made is still there')
            continue
        old, new = lines(was) if was else [], lines(left) if left else []
        added = [line for line in new if new.count(line) > old.count(line)]
        lost = [line for line in old if old.count(line) > new.count(line)]
        if added:
            problems.append(f'{path} still has what the install added: {list(dict.fromkeys(added))[:4]}')
        if lost:
            problems.append(f'{path} lost lines it had before the install: {list(dict.fromkeys(lost))[:4]}')
    return problems


def nothing_to_take_back():
    raise V.SetupError('path-removed has nothing to remove: the install added nothing that puts pb on a PATH, so this '
                       'run proves nothing')


def mac(t, account, device):
    mode = install_mode()
    with t.setup('what the one-liner fetches'):
        if mode == 'build':
            url = serve_build(t, device)
        else:
            url = config.install_url()
            note_published(t, url)
    person = Person(t, device)
    with t.setup('a new administrator who types their password for sudo'):
        person.create()
        if not t.broken('sudo-prompt-bypassed'):
            macsudo.require_password(t, device, person.name)
        elif not macsudo.skips_the_password(device, person.name):
            raise V.SetupError('sudo-prompt-bypassed: this Mac asks the new administrator for a password even without '
                               'the harness\'s rule, so nothing is bypassed and the run proves nothing')
    with t.setup('what puts commands on their PATH before the install'):
        person.startup_before = startup_state(device, person.home)
    # registered after the user's removal, so it runs before it
    t.cleanup(person.uninstall_check, 'the throwaway user runs pb uninstall; nothing of pb may be left')

    one_liner = f'curl -fsSL {url} | sh'
    t.note('one_liner', one_liner)
    with t.step('the one-liner typed into a fresh login shell'):
        window = person.shell()
        quiet = f'sleep {SILENCE}; ' if t.broken('silent-gap') else ''
        start = type_line(window, f'{quiet}{one_liner}; echo "PBE2E-END-$?"')
        said = T.converse(window, INSTALL_BOUND, password=person.password, approve=account.approve_cli_login,
                          secret=t.secret)
        keep_terminal(t, 'g33-install-terminal.log', window, start)
        t.note('sudo_prompts', said['prompts'])
    judge_install(t, window, said, start, with_sudo=True)
    window.kill()

    installed_state = startup_state(device, person.home)
    changed = sorted(path for path in {*person.startup_before, *installed_state}
                     if person.startup_before.get(path) != installed_state.get(path))
    t.note('path_changes_by_install', ', '.join(changed) or 'none')
    if t.broken('path-removed') and not take_back(device, person.startup_before, installed_state):
        nothing_to_take_back()
    with t.step('a new login shell runs plain pb status', independent=True):
        again = person.shell()
        began = time.monotonic()
        again.send('echo "PBE2E-PATH=$PATH"; pb status; echo "PBE2E-END-$?"\r')
        answered = T.converse(again, 120)
        keep_terminal(t, 'g33-new-shell-terminal.log', again, began)
        judge_new_shell(t, again, answered)
        again.kill()
    judge_online(t, account)


WINDOWS_READ_PATH = ("foreach ($scope in 'Machine','User') { foreach ($entry in "
                     "([string][Environment]::GetEnvironmentVariable('Path', $scope) -split ';')) "
                     '{ if ($entry) { "$scope|$entry" } } }')


def windows_path(device):
    """['Machine|entry', ..., 'User|entry', ...] from the registry."""
    return [line.strip() for line in device.sh(WINDOWS_READ_PATH, timeout=90).ok().stdout.splitlines() if '|' in line]


def added_entries(before, now):
    return [entry for entry in now if entry not in before]


def windows_take_back(device, added):
    """Takes exactly `added` out of the registry PATH of its scope."""
    for scope in ('Machine', 'User'):
        gone = [entry.partition('|')[2] for entry in added if entry.startswith(f'{scope}|')]
        if not gone:
            continue
        listed = ', '.join("'" + entry.replace("'", "''") + "'" for entry in gone)
        device.sh(f"$gone = @({listed}); $p = [string][Environment]::GetEnvironmentVariable('Path', '{scope}'); "
                  f"[Environment]::SetEnvironmentVariable('Path', ((($p -split ';') | Where-Object "
                  f"{{ $_ -and ($gone -cnotcontains $_) }}) -join ';'), '{scope}')", timeout=90).ok()


def judge_path_after_uninstall(device, before, openssh):
    """The ordinary uninstall check also asks that no PATH entry the install added is still in the registry, but for
    the one of an OpenSSH Paperboat installed in this cell (openssh: windows_openssh.Proof)."""
    ordinary = device.remaining_after_uninstall

    def with_path(sessions=0):
        return ordinary(sessions) + openssh.allow(added_entries(before, windows_path(device)))
    device.remaining_after_uninstall = with_path


def uninstall_parent_batch(pb_exe, receipt, rc, release):
    """The parent's batch: run `pb uninstall` (its JSON receipt to `receipt`, its exit code to `rc`), then wait
    until `release` exists. The echo stays on its own line so %ERRORLEVEL% is the uninstall's, not the line's."""
    return ('@echo off\r\n'
            f'"{pb_exe}" uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "%COMPUTERNAME%" --json '
            f'> "{receipt}" 2>&1\r\n'
            f'echo %ERRORLEVEL%>"{rc}"\r\n'
            ':pbe2e-wait\r\n'
            f'if exist "{release}" goto pbe2e-done\r\n'
            'ping 127.0.0.1 -n 2 >nul\r\n'
            'goto pbe2e-wait\r\n'
            ':pbe2e-done\r\n')


def windows_uninstall_status_path(receipt):
    """The completion_status_path of a pending Windows uninstall receipt, or None when the receipt is not one:
    a missing path, another state or a path outside a helper directory proves nothing (as windows.py checks)."""
    try:
        data = json.loads(receipt)
    except (TypeError, ValueError):
        return None
    if isinstance(data, dict) and isinstance(data.get('data'), dict):
        data = data['data']
    if not isinstance(data, dict) or data.get('state') != 'pending':
        return None
    path = data.get('completion_status_path')
    if not isinstance(path, str) or not re.match(STATUS_PATH, path, re.IGNORECASE) \
            or '\\..\\' in path or '\\.\\' in path:  # IGNORECASE: the driver matches it with PowerShell -match
        return None
    return path


def windows_uninstall_state(raw):
    """The state of a Windows uninstall helper status file. Anything else is a ValueError, never a state."""
    data = json.loads(raw)
    if not isinstance(data, dict) or data.get('schema') != STATUS_SCHEMA:
        raise ValueError('not a paperboat.windows-uninstall-status/v1 file')
    state = data.get('state')
    if not isinstance(state, str) or not state:
        raise ValueError('the status file has no state')
    return state


def windows_uninstall_from_installed_parent(t, device, openssh):
    """Windows: `pb uninstall` run by a process whose own executable is inside the install root. The elevated
    helper must wait for that parent as well as for the uninstall process: while the parent lives its state stays
    waiting_for_parent and the install root is still there; once the parent exits, the helper completes and
    nothing is left. The sabotage runs the same uninstall from cmd.exe in System32, outside the root, where the
    helper must not wait -- and this step must then FAIL."""
    with t.step('pb uninstall from the install root waits for that parent, then leaves nothing'):
        if not device.exists(WINDOWS_PB_EXE):
            t.note('uninstall_parent_not_checked', 'pb was never installed for the throwaway user')
            return
        outside = t.broken('uninstall-parent-outside-root')
        openssh.read_record()  # before this uninstall removes the record; the cleanup's read is guarded below
        removal_logs.save(t, device, "the install-root parent's pb uninstall", force=True)
        folder = device.path(device.workdir, f'uninstall-parent-{secrets.token_hex(4)}')
        receipt, rc, release = (device.path(folder, name) for name in ('receipt.json', 'rc.txt', 'release'))
        device.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(folder)} | Out-Null', timeout=60).ok()

        def release_parent():
            try:
                device.write(release, b'')
            except Exception:
                pass  # the harness purge ends a held parent; a dead cell's cleanup must not fail on the write

        t.cleanup(release_parent, 'let the held uninstall parent exit if the step died holding it')
        system32 = device.sh("[Environment]::SystemDirectory", timeout=60).ok().stdout.strip()
        parent = device.path(system32, 'cmd.exe') if outside else PARENT_EXE
        if not outside:
            device.sh(f'Copy-Item -LiteralPath {ps_quote(device.path(system32, "cmd.exe"))} '
                      f'-Destination {ps_quote(parent)} -Force', timeout=60).ok()
        device.write(device.path(folder, 'parent.cmd'),
                     uninstall_parent_batch(WINDOWS_PB_EXE, receipt, rc, release).encode())
        line = f'"{parent}" /c "{device.path(folder, "parent.cmd")}"'
        launched = device.sh(f'$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments '
                             f'@{{ CommandLine = {ps_quote(line)}; CurrentDirectory = {ps_quote(folder)} }}; '
                             f'"$($r.ReturnValue) $($r.ProcessId)"', timeout=90)
        words = launched.stdout.split()
        t.check(launched.code == 0 and len(words) == 2 and words[0] == '0' and words[1].isdigit(),
                f'the uninstall parent did not start detached: {t.redact(launched.output)[-600:]}')
        parent_pid = int(words[1])
        t.note('uninstall_parent', f'{"outside" if outside else "inside"} the install root, pid {parent_pid}')

        def parent_alive():
            try:
                return device.sh(f'if (Get-Process -Id {parent_pid} -ErrorAction SilentlyContinue) {{ "alive" }}',
                                 timeout=60).stdout.strip() == 'alive'
            except Exception:
                return False

        def receipt_path():
            if not device.exists(receipt):
                raise AssertionError('the uninstall has written no receipt yet')
            path = windows_uninstall_status_path(device.read(receipt).decode('utf-8-sig', 'replace'))
            if path is None:
                raise AssertionError(f'the receipt is not a pending uninstall: '
                                     f'{device.read(receipt).decode("utf-8-sig", "replace")[:200]!r}')
            return path

        def helper_state():
            try:
                return windows_uninstall_state(device.read(status_path))
            except Exception as problem:
                raise AssertionError(f'the helper status cannot be read: {problem}') from None

        try:
            status_path = t.wait_until(receipt_path, PARENT_HANDOFF_BOUND,
                                       'the pending uninstall receipt naming its status file', interval=2)
            t.note('uninstall_parent_status', status_path)

            def readable_state():
                return helper_state()  # any state: unreadable (being replaced) retries until the bound

            t.wait_until(readable_state, PARENT_HANDOFF_BOUND, 'the helper status file readable', interval=2)
            t.pause(PARENT_HOLD, 'the parent is held after the uninstall process exited: a helper that does not '
                                 'wait for it has left waiting_for_parent by now')
            state = t.wait_until(readable_state, PARENT_HANDOFF_BOUND,
                                 'the helper status file readable after the hold', interval=2)
            t.check(state == 'waiting_for_parent',
                    f'while the uninstall parent (pid {parent_pid}) was still running the helper said {state!r}, '
                    'not waiting_for_parent: it is not waiting for a parent inside the install root')
            t.check(device.exists(WINDOWS_PB_EXE),
                    'the install root was removed while the parent inside it was still running')
            t.check(parent_alive(), f'the uninstall parent (pid {parent_pid}) exited before the helper could be '
                                    'judged waiting for it')
        finally:
            release_parent()

        def completed():
            state = helper_state()
            assert state == 'completed', f'the helper says {state!r}'
            return True

        t.wait_until(completed, HELPER_LIMIT, 'the helper completes once the parent has exited', interval=2)
        t.check(parent_alive() is False, f'the uninstall parent (pid {parent_pid}) is still running')

        def nothing_left():
            try:
                left = device.leftovers()
            except Exception as problem:
                raise AssertionError(str(problem)[:300]) from None
            assert not left, f'left behind: {left}'
            return True

        t.wait_until(nothing_left, PARENT_DONE_BOUND, 'nothing of pb left after the parent-run uninstall',
                     interval=2)
        code = device.read(rc).decode('utf-8-sig', 'replace').strip()
        uninstall.keep(t, 'uninstall-parent.log',
                       device.read(receipt).decode('utf-8-sig', 'replace')
                       + f'\nparent pid {parent_pid}, uninstall exit {code}\n')
        t.equal(code, '0', 'the exit code of the uninstall the parent ran')


def powershell_window(device):
    """A new PowerShell with the user's profile, in a window wide enough for the approval link: over ssh it would be
    80 columns, and a wrapped link is cut in two."""
    window = device.terminal('powershell -NoLogo')
    T.wait_for(window, WINDOWS_PROMPT, 90, 'a PowerShell prompt')
    shown = len(str(window.screen()))
    window.send('mode con: cols=250 lines=3000\r')
    T.wait_for(window, WINDOWS_PROMPT, 60, 'a PowerShell prompt after widening the window', since=shown)
    return window


# A window a person opens from the desktop takes PATH from the registry, which is all the installer writes. sshd hands
# its sessions the PATH it had itself, which can be older than the install.
REGISTRY_PATH = ('$env:Path = [Environment]::GetEnvironmentVariable("Path","Machine") + ";" + '
                 '[Environment]::GetEnvironmentVariable("Path","User"); ')


def windows(t, account, device):
    mode = install_mode()
    with t.setup('what the one-liner fetches'):
        if mode == 'build':
            url = serve_windows_build(t, device)
        else:
            url = config.install_url()
            note_published(t, url)
    t.note('windows_not_reproduced', 'the ssh session is already elevated and has no desktop: no UAC prompt or window '
                                     'a person would see can be shown')
    device.pb_path = ''
    with t.setup('PATH before the install'):
        before = windows_path(device)
        # a published release's source is not known here, so its record is used when there and not demanded
        writes = mode == 'build' and windows_openssh.writes_record(build.info()['commit'])
        openssh = windows_openssh.Proof(t, device, writes)
        openssh.before_install(before)
        judge_path_after_uninstall(device, before, openssh)
    # registered after the machine was claimed, so it runs before the uninstall check that removes the record;
    # the parent step below uninstalls pb in the body and reads it there first, and a second read of the gone
    # record would only overwrite what the first read proved
    def read_record_once():
        if openssh.records is None:
            openssh.read_record()
    t.cleanup(read_record_once, 'read the record of who installed OpenSSH, before pb uninstall removes it')
    one_liner = f'irm {url} | iex'
    t.note('one_liner', one_liner)
    with t.step('the one-liner typed into a new PowerShell'):
        window = powershell_window(device)
        quiet = f'Start-Sleep {SILENCE}; ' if t.broken('silent-gap') else ''
        typed_at = len(str(window.screen()))
        start = type_line(window, f'{quiet}{one_liner}')
        said = T.converse(window, INSTALL_BOUND, approve=account.approve_cli_login, secret=t.secret,
                          status=WINDOWS_STATUS, since=typed_at)
        keep_terminal(t, 'g33-install-terminal.log', window, start)
        if device.sh("if (Test-Path 'C:\\Program Files\\Paperboat') { 'installed' }", timeout=60).stdout.strip():
            device.installed()  # from here the ordinary uninstall check holds `pb uninstall` to account
    judge_install(t, window, said, start, with_sudo=False)
    window.kill()

    added = added_entries(before, windows_path(device))
    t.note('path_changes_by_install', ', '.join(added) or 'none')
    if t.broken('path-removed'):
        if not added:
            nothing_to_take_back()
        windows_take_back(device, added)
    with t.step('a new PowerShell runs plain pb status', independent=True):
        again = powershell_window(device)
        began = time.monotonic()
        typed_at = len(str(again.screen()))
        again.send(REGISTRY_PATH + '"PBE2E-PATH=$env:Path"; pb status\r')
        answered = T.converse(again, 120, status=WINDOWS_STATUS, since=typed_at)
        keep_terminal(t, 'g33-new-shell-terminal.log', again, began)
        judge_new_shell(t, again, answered)
        again.kill()
    judge_online(t, account)
    windows_uninstall_from_installed_parent(t, device, openssh)


@golden('G-33', title='a person at a terminal: published one-liner, pb login, then pb by name in a new shell',
        server_logs_always=True,
        platforms=(P.MACOS, P.WINDOWS),
        asserts=['the published one-liner, typed into a fresh login shell on a real terminal with no token or added '
                 'environment, ends in the pb login approval and, once approved in the browser, signed in',
                 'macOS: an administrator who needs a password for sudo is asked for it at the terminal, and what they '
                 'type is taken',
                 'while installing and pairing the terminal never shows nothing new for more than 10 s',
                 'a new login shell runs plain `pb status`, found on the PATH the installer left',
                 'the account lists the machine Online',
                 'pb uninstall by that user leaves nothing behind, shell startup files and PATH as before the install; '
                 'the Inbox that never received a file is gone with ~/Paperboat',
                 'Windows: only Microsoft OpenSSH and its one PATH entry may stay, and only when Paperboat installed '
                 'them in this run; the result then says so (allowed_leftover)',
                 'Windows: pb uninstall run by a process inside the install root is waited for by the cleanup '
                 'helper (its parent held, the root still there), and once that parent exits nothing is left'],
        timeout=2100, needs=['account', 'devices:1'],
        breaks={'path-removed': 'whatever the install added to shell startup files or PATH is put back as it was',
                'silent-gap': 'the terminal shows nothing for 12 s before the one-liner runs',
                'sudo-prompt-bypassed': 'macOS: the person is not made to type a password (the pool runner\'s own '
                                        'rule lets them sudo without one)',
                'uninstall-parent-outside-root': 'Windows: the process that runs pb uninstall is outside the '
                                                  'install root, so the helper must not wait for it'})
def run(t):
    account = t.account()
    device = t.device('machine', unused=True)  # a stranger's machine: pb was never installed on it
    (windows if device.is_windows else mac)(t, account, device)
