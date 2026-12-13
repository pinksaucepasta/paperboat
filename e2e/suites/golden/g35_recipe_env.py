"""G-35: a machine paired from a recipe gets the recipe's vault values system-wide, follows a changed value, and loses them on uninstall.

A creator machine of a throwaway account makes an ENV vault with one value (it contains a space) and a recipe that reads the
vault. A fresh machine pairs from the recipe, and the value must be in everything new that starts on it: a non-interactive ssh
command, an interactive login shell, a new service-manager job (a systemd user unit, a launchd job, a process started by Windows'
Task Scheduler with the machine environment) and `pb exec`; a stock container without systemd gets it through `pb daemon start`
and `pb env run`, and a login shell in it. A changed value must arrive within 6 minutes. `pb uninstall` takes it away again and
leaves nothing behind. On Windows a process already running when the changed value is applied to the
machine environment must also receive the `WM_SETTINGCHANGE` (`Environment`) broadcast: a listener
started before the change records it (every surface above is a new process reading the registry).

On the Linux cell the account's other ENV features are run too, by the checks of tools/device-smoke as they are (fixtures/envsmoke.py
stages and runs them; one golden step per check): personal values and per-machine overrides (env_scopes.py), a revoke that withholds
nothing from the survivors and the owner's rotation (env_revoke_rotation.py), a team's ENV scope with grants, roles, rotation, revoke
and reset (env_team_scopes.py, a paid throwaway team made as G-15 makes one), and the vault's lock, password, recovery, remove, resume
and reset (env_vault_lifecycle.py). The other platforms claim the same hosts and leave them idle (the host budget is per row)."""
import json
import re
import secrets

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build, envsmoke, teams
from e2e.platforms.windows import ps_quote
from e2e.suites.golden import common, g13_ssh, sshsetup

UPDATE_BOUND = 360  # the user's bound for a changed value to reach the machine
PAIR_BOUND = 300
BROADCAST_BOUND = 60  # slack after the changed value is everywhere: the product sends the broadcast itself
# (SendMessageTimeout, at most 5 s in broadcastEnvironmentChange) during the same registry write
LISTENER_SECONDS = 600  # the listener exits by itself this long after it starts, if the harness never stops it
LISTENER_READY_BOUND = 120
SCOPES_KEYS = ('personal_in_exec_and_terminal', 'rotate_preserves_values', 'override_isolated_to_machine',
               'unset_restores_and_removes', 'never_in_output_or_diagnostics')
REVOKE_KEYS = ('survivor_untouched_by_revoke',)
TEAM_KEYS = ('reset_creates_an_empty_scope', 'no_access_before_grant', 'grant_and_sync_give_access', 'roles_are_enforced',
             'rotate_preserves_values', 'revoke_fences_the_member', 'reset_discards_values', 'cleanup_ok')
LIFECYCLE_KEYS = ('lock_unlock', 'password_rewrap', 'recovery_replace_recover', 'remove_then_unlock', 'resume',
                  'reset_deletes_values')
TOKEN = re.compile(r'pbr_[a-z0-9]{10}_[a-z0-9]{52}')


def variable_name(tag):
    """A valid, non-reserved variable name for this cell."""
    return 'G35_' + re.sub(r'[^A-Za-z0-9]', '', tag).upper()


def value_of(tag, word):
    """A value with a space, a quote and a dollar sign: what a shell hook gets wrong first."""
    return f"{word} value {tag} it's $HOME"


def recipe_source(vault):
    return json.dumps({'env': {'vaults': [vault]}}, indent=2) + '\n'


def echo_command(device, name):
    """The command that prints the variable's value and nothing else, for the shell `device` runs commands in."""
    if device.is_windows:
        return f'[Console]::Out.Write($env:{name})'
    return f'printenv {name}'


def ssh_command(device, name):
    """The same for a command `pb ssh` runs (Windows OpenSSH runs it in cmd.exe)."""
    return f'echo %{name}%' if device.is_windows else f'printenv {name}'


def scan_command(device, name):
    """Lists where on the machine the variable still is, empty when nowhere. Not for Windows (see windows_scan)."""
    files = '/etc/environment /etc/profile.d /etc/systemd /etc/bash.bashrc /etc/bashrc /etc/zshenv /etc/zsh /etc/fish /etc/paperboat'
    return f'grep -rIl {name} {files} 2>/dev/null; true'


def windows_scan(name):
    return (f"[Environment]::GetEnvironmentVariable('{name}','Machine'); "
            "if (Test-Path (Join-Path $env:ProgramData 'Paperboat\\env-hook.json')) { 'env-hook.json' }")


# A hidden top-level window in a detached PowerShell process. It records every WM_SETTINGCHANGE it receives as
# "<utc iso> <lParam string>" in the seen file, writes a ready file (its creation time and pid) once the window
# exists, and exits by itself after `seconds`: the message loop polls PeekMessage against that deadline, so no
# harness action is needed for it to end. Started through Win32_Process.Create (as the Windows driver's fixture
# web server is), so the ssh session that launched it ending does not end it, and it sits in the sshd session the
# pb service shares, where the product's broadcast (HWND_BROADCAST) reaches it.
_ENV_LISTENER_CSHARP = r'''
using System;
using System.Globalization;
using System.IO;
using System.Runtime.InteropServices;
using System.Threading;

public static class Pbe2eEnvListener {
    const uint WM_SETTINGCHANGE = 0x001A;
    delegate IntPtr WndProcRoutine(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
    static readonly WndProcRoutine proc = Proc;
    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    struct WNDCLASS {
        public uint style;
        public WndProcRoutine lpfnWndProc;
        public int cbClsExtra;
        public int cbWndExtra;
        public IntPtr hInstance;
        public IntPtr hIcon;
        public IntPtr hCursor;
        public IntPtr hbrBackground;
        public string lpszMenuName;
        public string lpszClassName;
    }
    [StructLayout(LayoutKind.Sequential)]
    struct MSG {
        public IntPtr hwnd;
        public uint message;
        public IntPtr wParam;
        public IntPtr lParam;
        public uint time;
        public int ptX;
        public int ptY;
    }
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    static extern ushort RegisterClassW(ref WNDCLASS windowClass);
    [DllImport("user32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    static extern IntPtr CreateWindowExW(uint exStyle, string className, string windowName, uint style,
        int x, int y, int width, int height, IntPtr parent, IntPtr menu, IntPtr instance, IntPtr param);
    [DllImport("user32.dll")]
    static extern IntPtr DefWindowProcW(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam);
    [DllImport("user32.dll")]
    static extern bool DestroyWindow(IntPtr hWnd);
    [DllImport("user32.dll")]
    static extern bool PeekMessageW(out MSG msg, IntPtr hWnd, uint min, uint max, uint remove);
    [DllImport("user32.dll")]
    static extern bool TranslateMessage(ref MSG msg);
    [DllImport("user32.dll")]
    static extern IntPtr DispatchMessageW(ref MSG msg);
    [DllImport("kernel32.dll", CharSet = CharSet.Unicode)]
    static extern IntPtr GetModuleHandleW(string moduleName);

    static string seenFile;
    static string Stamp() { return DateTime.UtcNow.ToString("o", CultureInfo.InvariantCulture); }
    static IntPtr Proc(IntPtr hWnd, uint msg, IntPtr wParam, IntPtr lParam) {
        if (msg == WM_SETTINGCHANGE) {
            string name = lParam == IntPtr.Zero ? "" : Marshal.PtrToStringUni(lParam);
            try { File.AppendAllText(seenFile, Stamp() + " " + name + Environment.NewLine); } catch { }
        }
        return DefWindowProcW(hWnd, msg, wParam, lParam);
    }
    public static void Run(string file, string readyFile, int seconds) {
        seenFile = file;
        WNDCLASS wc = new WNDCLASS();
        wc.lpfnWndProc = proc;
        wc.hInstance = GetModuleHandleW(null);
        wc.lpszClassName = "Pbe2eEnvChangeListener";
        if (RegisterClassW(ref wc) == 0) throw new System.ComponentModel.Win32Exception(Marshal.GetLastWin32Error());
        string readyStamp = Stamp();  # before the window exists, so no broadcast it hears predates the stamp
        IntPtr hWnd = CreateWindowExW(0, wc.lpszClassName, "pbe2e-env-change-listener", 0, 0, 0, 16, 16,
            IntPtr.Zero, IntPtr.Zero, wc.hInstance, IntPtr.Zero);
        if (hWnd == IntPtr.Zero) throw new System.ComponentModel.Win32Exception(Marshal.GetLastWin32Error());
        File.WriteAllText(readyFile, readyStamp + " " + System.Diagnostics.Process.GetCurrentProcess().Id + Environment.NewLine);
        DateTime deadline = DateTime.UtcNow.AddSeconds(seconds);
        MSG msg;
        while (DateTime.UtcNow < deadline) {
            while (PeekMessageW(out msg, IntPtr.Zero, 0, 0, 1)) {
                TranslateMessage(ref msg);
                DispatchMessageW(ref msg);
            }
            Thread.Sleep(25);
        }
        DestroyWindow(hWnd);
    }
}
'''


def env_change_listener_script(seconds=LISTENER_SECONDS):
    """The listener as a PowerShell script: compile the window class, run its loop, and put any failure in
    <ready file>.error so the harness can name it instead of timing out on a ready file that never comes."""
    return ('param([string]$SeenFile, [string]$ReadyFile, [int]$Seconds = ' + str(int(seconds)) + ')\n'
            'try {\n'
            "Add-Type -TypeDefinition @'\n" + _ENV_LISTENER_CSHARP + "'@ -Language CSharp\n"
            '[Pbe2eEnvListener]::Run($SeenFile, $ReadyFile, $Seconds)\n'
            '} catch {\n'
            "    try { [IO.File]::WriteAllText($ReadyFile + '.error', $_.Exception.ToString()) } catch { }\n"
            '    exit 1\n'
            '}\n')


def broadcast_seen_in(text, since):
    """True when `text` (the listener's seen file) holds an Environment broadcast at or after `since` (the ready
    file's timestamp; both are the listener's own round-trip UTC stamps, so they compare as strings)."""
    for line in text.splitlines():
        parts = line.split()
        if len(parts) >= 2 and parts[1] == 'Environment' and parts[0] >= since:
            return True
    return False


def _listener_ready_since(device, ready_path, error_path):
    if device.exists(error_path):
        raise AssertionError('the WM_SETTINGCHANGE listener failed to start: '
                             + device.read(error_path).decode('utf-8', 'replace')[-500:])
    if not device.exists(ready_path):
        return ''
    return device.read(ready_path).decode().split()[0]


def start_env_change_listener(t, device):
    """Start the listener on `device` and wait until its window exists. Registers the cleanup (stop it, remove
    its files) before returning — the caller changes the machine environment only after this returns, so the
    cleanup is registered before the change on every path. Returns (directory, seen path, ready stamp, pid)."""
    directory = device.path(device.workdir, 'g35-env-change-listener')
    seen, ready = device.path(directory, 'seen.txt'), device.path(directory, 'ready.txt')
    device.sh(f'New-Item -ItemType Directory -Force -Path {ps_quote(directory)} | Out-Null', timeout=60).ok()
    device.write(device.path(directory, 'listener.ps1'), env_change_listener_script().encode('utf-8-sig'))
    line = (f'powershell.exe -NoProfile -ExecutionPolicy Bypass -File "{device.path(directory, "listener.ps1")}" '
            f'-SeenFile "{seen}" -ReadyFile "{ready}" -Seconds {LISTENER_SECONDS}')
    started = device.sh('$r = Invoke-CimMethod -ClassName Win32_Process -MethodName Create -Arguments '
                        f'@{{ CommandLine = {ps_quote(line)}; CurrentDirectory = {ps_quote(device.workdir)} }}; '
                        'if ($r.ReturnValue -ne 0) { exit 1 }; $r.ProcessId', timeout=90)
    pid_text = started.ok().stdout.strip().splitlines()[-1].strip()
    assert pid_text.isdigit(), f'the listener process was not started: {started.output[-400:]}'
    pid = int(pid_text)
    t.cleanup(lambda: t.check(stop_env_change_listener(device, (directory, seen, '', pid)),
                              'the WM_SETTINGCHANGE listener is still running or its files remain'),
              'the WM_SETTINGCHANGE listener on the target')
    try:
        since = t.wait_until(lambda: _listener_ready_since(device, ready, ready + '.error'), LISTENER_READY_BOUND,
                             'the WM_SETTINGCHANGE listener window to exist', interval=2)
    except BaseException:
        stop_env_change_listener(device, (directory, seen, '', pid))
        raise
    return directory, seen, since, pid


def stop_env_change_listener(device, listener):
    """Stop the listener by pid (only while that pid is still the listener: its command line names its script,
    so a reused pid is never killed) and remove its directory. True when both are gone; safe to run twice."""
    directory, _seen, _since, pid = listener
    script = ('$running = Get-CimInstance Win32_Process -ErrorAction SilentlyContinue | '
              f'Where-Object {{ $_.ProcessId -eq {int(pid)} -and $_.CommandLine -like \'*g35-env-change-listener*\' }}; '
              f'if ($running) {{ Stop-Process -Force -Id {int(pid)} -ErrorAction SilentlyContinue }}; '
              'Start-Sleep -Milliseconds 500; '
              f'Remove-Item -Recurse -Force -LiteralPath {ps_quote(directory)} -ErrorAction SilentlyContinue; '
              f'if (Test-Path -LiteralPath {ps_quote(directory)}) {{ exit 1 }}; '
              '$running = Get-CimInstance Win32_Process -ErrorAction SilentlyContinue | '
              f'Where-Object {{ $_.ProcessId -eq {int(pid)} -and $_.CommandLine -like \'*g35-env-change-listener*\' }}; '
              'if ($running) { exit 1 }; exit 0')
    return device.sh(script, timeout=90).code == 0


def env_change_seen(device, listener):
    """The wait probe: the listener recorded an Environment broadcast after it became ready."""
    try:
        text = device.read(listener[1]).decode('utf-8', 'replace')
    except Exception:  # noqa: BLE001 a missing or momentarily locked seen file is "not yet"
        return False
    return broadcast_seen_in(text, listener[2])


def same(got, wanted):
    return got.replace('\r\n', '\n').rstrip('\n') == wanted


def source_problems(recipe_rows, direct_rows, alias, recipe):
    """What is wrong with GET /machines?source=recipe and ?source=direct for the machine paired from `recipe` as `alias`
    (the server adds -<n> when the name was taken). The recipe list has it once, carrying the recipe's name; the direct list
    has no recipe machine at all."""
    mine = re.compile(rf'^{re.escape(alias)}(-\d+)?$')
    found = [row for row in recipe_rows if mine.match(row.get('alias') or '')]
    problems = []
    if len(found) != 1:
        problems.append(f'source=recipe lists {len(found)} machines called {alias}: {[r.get("alias") for r in recipe_rows]}')
    elif found[0].get('recipe') != recipe:
        problems.append(f'source=recipe lists {alias} with recipe {found[0].get("recipe")!r}, wanted {recipe!r}')
    problems += [f'source=direct lists the recipe machine {row.get("alias")}' for row in direct_rows
                 if mine.match(row.get('alias') or '') or row.get('recipe')]
    return problems


@golden('G-35', title='recipe machine gets the vault value system-wide, follows a change, loses it on uninstall',
        platforms=(P.LINUX, P.MACOS, P.WINDOWS, P.DEBIAN),
        asserts=['a machine paired from a recipe whose vault has a value (with a space) has it in a non-interactive ssh '
                 'command, an interactive login shell, a new service-manager job (systemd unit, launchd job, Windows '
                 'service-started process) and `pb exec`',
                 'in a stock container without systemd, `pb daemon start` then `pb env run -- env` shows the value, and '
                 'so does a login shell (`bash -lc env`)',
                 '`GET /v1/machines?source=recipe` lists the recipe machine with `recipe` = the recipe\'s name and `source=direct` '
                 'does not, `source=bogus` is 400; the console\'s Recipe machines tab (hidden while there is none and no search) '
                 'lists it with its count and the Machines tab does not',
                 'a value changed in the vault reaches the machine within 6 minutes',
                 'Windows: a process already running when the changed value is applied receives '
                 'WM_SETTINGCHANGE with lParam Environment (broadcastEnvironmentChange), heard by a listener '
                 'started before the change',
                 '`pb uninstall` removes the value from every one of those places and leaves nothing behind',
                 'Linux: a value of the account\'s own (non-recipe) ENV vault, set with `pb env set`, shows in a new interactive '
                 'shell after `pb env hook --install`, in `pb env run` and in `pb exec`, and is gone from all three once it is '
                 'removed',
                 'Linux: a personal value and a per-machine override reach new execs and terminals of the right machines, `pb env list` '
                 'names them, unsetting restores and removes, `pb env rotate` keeps them, and no value is in any output or diagnostics '
                 '(env_scopes.py)',
                 'Linux: a revoked machine changes nothing for the surviving machine, and `pb env rotate` re-seals it at a newer fence '
                 'without giving the revoked machine the rotated delivery (env_revoke_rotation.py)',
                 'Linux: a team ENV scope is empty at first, closed to a member before the grant, open after grant and sync, refuses a '
                 'read-only member to set, rotate or reset, follows a rotation, fences a revoked member and is emptied by reset '
                 '(env_team_scopes.py)',
                 'Linux: the ENV vault locks and unlocks, rewraps its password, replaces and recovers with its recovery code, survives '
                 'removal of local custody, resumes, and a reset deletes the personal values (env_vault_lifecycle.py)'],
        timeout=3600, needs=['account:2', 'browser', 'team', 'devices:4'],
        breaks={'value-not-changed': 'the vault value is not changed, so the machine cannot follow it',
                'value-left-behind': 'the value is written into a login-shell file again after the uninstall',
                'normal-value-kept': 'the account\'s own vault value is not removed before the removal checks',
                'scopes-wrong-target': 'the scopes check is pointed at a machine that is not the account\'s',
                'vault-wrong-password': 'the vault lifecycle check is given a password that is not the vault\'s'})
def run(t):
    account = t.account()
    linux = t.platform == P.LINUX
    member = t.account('member') if linux else None
    creator = t.machine(account, 'creator', platform=P.LINUX)
    with t.setup('pb login on the creator'):
        common.sign_in(t, creator, account)
    if linux:  # a machine to revoke, and the machine of the team's member
        revokee = t.machine(account, 'revokee', platform=P.LINUX)
        teammate = t.machine(member, 'teammate', platform=P.LINUX)
        with t.setup('pb login on the teammate'):
            common.sign_in(t, teammate, member)
        team = teams.create_with_member(t, account, member)  # before the first step: a failed purchase skips nothing
        t.secret(member.email)
    else:  # the host budget is the same on every platform of a row; these two stay unused
        for spare in ('spare1', 'spare2'):
            t.device(spare, platform=P.LINUX)
    container = t.platform in P.CONTAINERS
    target = t.device('target')
    alias = t.unique('g35m')
    with t.setup('install pb on the target'):
        target.install_build(build.manifest()).ok()
        if not container:
            sshsetup.ensure_sshd(t, target)
    tag = t.unique('g35')
    name, vault = variable_name(tag), t.unique('g35v')
    first, second = value_of(tag, 'first'), value_of(tag, 'second')
    password = t.secret('Pw-' + secrets.token_urlsafe(18))

    with t.setup('the vault and its value on the creator'):
        creator.pb('env', 'init', '--password-stdin', input=password + '\n', timeout=240).ok()
        creator.pb('env', 'unlock', '--password-stdin', input=password + '\n', timeout=120).ok()
        creator.pb('env', 'vault', 'create', vault, timeout=120).ok()
        creator.pb('env', 'set', name, '--vault', vault, '--value-stdin', input=first, timeout=120).ok()
    t.cleanup(lambda: creator.pb('env', 'vault', 'delete', vault, timeout=90), f'vault {vault}')

    recipe = t.unique('g35r')
    with t.setup('the recipe'):
        path = creator.path(creator.workdir, f'{recipe}.jsonc')
        creator.write(path, recipe_source(vault).encode())
        made = creator.pb('recipe', 'create', '-f', path, '--json', timeout=120).ok()
        found = TOKEN.findall(f'{made.stdout}{made.stderr}')
        for secret in found:
            t.secret(secret)
        recipe_token = found[0] if found else None
    t.cleanup(lambda: revoke_recipe(creator, recipe), f'recipe {recipe}')

    console = t.browser(account, 'console')
    with t.step('the Recipe machines tab is hidden while the account has no recipe machine', independent=True):
        t.equal(account.machines('recipe'), [], 'recipe machines of the account before the pairing')
        console.run('console_machine_tabs', args={'recipes': 0}, timeout=300)

    with t.step('pair from the recipe'):
        t.check(recipe_token, 'pb recipe create printed no recipe token')
        paired = target.pb('pair', '--name', alias, '--json', env={'PB_RECIPE': recipe_token}, timeout=PAIR_BOUND)
        t.check(paired.code == 0, f'pb pair exit {paired.code}: {(paired.stdout + paired.stderr)[-400:]}')
        t.check(recipe_token not in paired.stdout + paired.stderr, 'pb pair printed the recipe token')
        target.name = alias
        if container:
            # A container carries PB_RECIPE in its own environment, so `pb daemon start` pairs from it (a root
            # container without systemd cannot pair in `pb pair`: it is told to run the daemon).
            started = target.pb('daemon', 'start', env={'PB_RECIPE': recipe_token}, timeout=180)
            t.check(started.code == 0, f'pb daemon start exit {started.code}: {(started.stdout + started.stderr)[-400:]}')

    def exec_value():
        result = creator.pb('exec', alias, '--timeout', '60s', '--', *echo_argv(target, name), timeout=120)
        assert result.code == 0, f'exit {result.code}: {(result.stderr or result.stdout)[-300:]}'
        return result.stdout

    surfaces = {}  # label -> function giving the value a NEW process on the target sees

    def login_shell():
        if target.is_windows:
            # Single quotes: the shell the command runs in is PowerShell, which expands $env:NAME in double quotes
            # before the new process starts, so the value itself would be parsed as code.
            return target.sh(f"powershell -NoProfile -Command '{echo_command(target, name)}'", timeout=90).ok().stdout
        if target.platform == P.MACOS:
            return target.sh(f'zsh -l -i -c "printenv {name}"', timeout=90).ok().stdout
        return target.sh(f'bash -l -i -c "printenv {name}" 2>/dev/null', timeout=90).ok().stdout

    def service_job():
        return service_value(target, name, tag)

    surfaces['pb exec'] = exec_value
    surfaces['interactive login shell'] = login_shell
    if container:
        surfaces['pb env run'] = lambda: target.pb('env', 'run', '--', 'printenv', name, timeout=90).ok().stdout
        surfaces['docker exec bash -lc env'] = lambda: target.sh(f'bash -lc "printenv {name}"', timeout=90).ok().stdout
    else:
        surfaces['non-interactive ssh'] = lambda: g13_ssh.remote_ssh(creator, target, ssh_command(target, name)).stdout
        surfaces['new service-manager job'] = service_job
        with t.step('pb ssh reaches the target', independent=True):
            g13_ssh.first_connect(t, creator, target)

    def check_all(wanted, when):
        failed = []
        for label, read in surfaces.items():
            try:
                got = read()
            except Exception as problem:  # noqa: BLE001 every surface is judged, none stops the others
                failed.append(f'{label}: {type(problem).__name__}: {str(problem)[-160:]}')
                continue
            if not same(got, wanted):
                failed.append(f'{label}: {got!r}')
        t.check(not failed, f'{when}: the value {wanted!r} is not what these see: ' + '; '.join(failed))

    with t.step('the value is everywhere new on the machine', independent=True):
        t.wait_until(lambda: same(exec_value(), first), PAIR_BOUND, 'pb exec to see the recipe value', interval=6)
        check_all(first, 'after pairing')

    with t.step('the machine is listed as a recipe machine: API source=recipe|direct and the console tab', independent=True):
        t.wait_until(lambda: any(row.get('alias', '').startswith(alias) for row in account.machines('recipe')), 120,
                     'the recipe machine in GET /v1/machines?source=recipe', interval=5)
        recipe_rows, direct_rows = account.machines('recipe'), account.machines('direct')
        problems = source_problems(recipe_rows, direct_rows, alias, recipe)
        t.check(not problems, '; '.join(problems))
        status, answer = account.api('GET', '/machines?source=bogus')
        t.equal(status, 400, f'GET /v1/machines?source=bogus status ({str(answer)[:200]})')
        shown = next(row for row in recipe_rows if row['alias'].startswith(alias))
        console.run('console_machine_tabs', args={'recipes': len(recipe_rows), 'id': shown['id'], 'name': shown['alias']}, timeout=300)

    with t.step('a changed value arrives within 6 minutes', independent=True):
        # Windows: a process already running must be told the machine environment changed, not only new
        # processes reading the registry. The listener (and its cleanup) starts before the value changes.
        listener = start_env_change_listener(t, target) if target.is_windows else None
        try:
            if not t.broken('value-not-changed'):
                creator.pb('env', 'set', name, '--vault', vault, '--value-stdin', input=second, timeout=120).ok()
            t.wait_until(lambda: same(exec_value(), second), UPDATE_BOUND, 'the changed value to reach the machine', interval=10)
            check_all(second, 'after the change')
            if listener is not None:
                t.wait_until(lambda: env_change_seen(target, listener), BROADCAST_BOUND,
                             'the already-running listener to receive WM_SETTINGCHANGE Environment', interval=2)
        finally:
            if listener is not None:  # the registered cleanup runs the same stop again as the backstop
                stop_env_change_listener(target, listener)

    if linux:
        normal_vault(t, creator, tag)
        smoke_checks(t, creator, target, revokee, teammate, team, member, password)

    with t.step('pb uninstall removes the value and leaves nothing behind', independent=True):
        result = target.uninstall()
        t.equal(result.code, 0, f'pb uninstall exit ({result.output[-800:]})')
        if t.broken('value-left-behind') and not target.is_windows:
            target.sh(f"echo 'export {name}=x' | sudo -n tee -a /etc/environment >/dev/null", timeout=60)
        if target.is_windows:
            left = target.sh(windows_scan(name), timeout=90).stdout.strip()
        else:
            left = target.sh(scan_command(target, name), timeout=90).stdout.strip()
            if target.platform == P.MACOS:
                left += target.sh(f'launchctl getenv {name}', timeout=60).stdout.strip()
        t.check(not left, f'the value or the hook is still on the machine after the uninstall: {left!r}')
        if not container:
            t.check(not service_value(target, name, tag), 'a new service-manager job still sees the value')
        remaining = target.installed_leftovers() if container else target.leftovers()
        t.check(not remaining, f'pb uninstall left behind: {remaining}')


def echo_argv(device, name):
    return ['powershell', '-NoProfile', '-Command', echo_command(device, name)] if device.is_windows else ['printenv', name]


def service_value(device, name, tag):
    """The value a job started by the service manager as root/SYSTEM sees: a system-manager systemd unit, a launchd job in
    the system domain, a SYSTEM process started by Windows' Task Scheduler. Empty when none."""
    job = f'pbe2e-{tag}'
    if device.is_windows:
        # a fixed absolute path: the action's argument is a literal string, so $env:TEMP in it would never expand (and
        # SYSTEM's TEMP is not the ssh user's anyway)
        out = f'C:\\Windows\\Temp\\{job}.txt'
        script = (f"$a = New-ScheduledTaskAction -Execute 'cmd.exe' -Argument '/c echo %{name}%> {out}'; "
                  f"Register-ScheduledTask -TaskName {job} -Action $a -User SYSTEM -RunLevel Highest -Force | Out-Null; "
                  f"Start-ScheduledTask -TaskName {job}; Start-Sleep -Seconds 5; "
                  f"Unregister-ScheduledTask -TaskName {job} -Confirm:$false; "
                  f"if (Test-Path '{out}') {{ Get-Content '{out}' -Raw; Remove-Item '{out}' }}")
        return device.sh(script, timeout=120).stdout.strip().replace(f'%{name}%', '')
    if device.platform == P.MACOS:
        # root's job in the system domain, where the machine-wide values are set (a job submitted by the ssh user lands in
        # its own user domain)
        out = f'/tmp/{job}.txt'
        script = (f'sudo -n launchctl submit -l {job} -o {out} -e {out} -- /usr/bin/printenv {name}; sleep 4; '
                  f'sudo -n launchctl remove {job} 2>/dev/null; cat {out} 2>/dev/null; sudo -n rm -f {out}')
        return device.sh(script, timeout=90).stdout.rstrip('\n')
    script = f'sudo -n systemd-run --quiet --pipe --wait --collect --unit={job} printenv {name} 2>/dev/null; true'
    return device.sh(script, timeout=90).stdout.rstrip('\n')


def revoke_recipe(creator, recipe):
    """Cleanup: revoke the recipe (removes its machines); the confirmation code comes with the first call."""
    first = creator.pb('recipe', 'revoke', recipe, '--json', timeout=90)
    step = common.payload(common.document(first.stdout or first.stderr))
    code = (step.get('confirmation_token') or step.get('confirm')) if isinstance(step, dict) else None
    if code:
        creator.pb('recipe', 'revoke', recipe, '--confirm', code, '--json', timeout=90)


def normal_vault(t, creator, tag):
    """The account's own ENV vault on a normally paired machine (the creator): a value, the shell hook, pb env run and pb exec,
    then its removal. The creator's ENV vault is unlocked already; the value is the account's personal one, so it applies to
    every machine of the account."""
    name = 'G35N_' + re.sub(r'[^A-Za-z0-9]', '', tag).upper()
    value = value_of(tag, 'personal')

    def shell():
        return creator.sh(f'bash -i -c "printenv {name}" 2>/dev/null; true', timeout=90).stdout

    def run_env():
        return creator.pb('env', 'run', '--', 'printenv', name, timeout=90).stdout

    def executed():
        result = creator.pb('exec', creator.name, '--timeout', '60s', '--', 'printenv', name, timeout=120)
        return result.stdout if result.code == 0 else ''

    t.cleanup(lambda: creator.pb('env', 'hook', '--uninstall', timeout=60), 'the ENV shell hook on the creator')
    t.cleanup(lambda: unset(creator, name), f'ENV value {name}')
    with t.step('a value of the account\'s own vault shows in a new shell, pb env run and pb exec', independent=True):
        creator.pb('env', 'set', name, '--value-stdin', '--json', input=value, timeout=120).ok()
        installed = creator.pb('env', 'hook', '--install', timeout=90)
        t.check(installed.code == 0, f'pb env hook --install exit {installed.code}: {(installed.stdout + installed.stderr)[-300:]}')
        t.wait_until(lambda: same(shell(), value), 90, 'a new interactive shell to show the value', interval=5)
        t.wait_until(lambda: same(run_env(), value), 90, 'pb env run to show the value', interval=5)
        t.wait_until(lambda: same(executed(), value), 150, 'pb exec to show the value', interval=10)
    with t.step('the removed value is gone from a new shell, pb env run and pb exec', independent=True):
        if not t.broken('normal-value-kept'):
            unset(creator, name)
        t.wait_until(lambda: not shell().strip(), 90, 'a new shell to lose the value', interval=5)
        t.wait_until(lambda: not run_env().strip(), 90, 'pb env run to lose the value', interval=5)
        t.wait_until(lambda: not executed().strip(), 150, 'pb exec to lose the value', interval=10)


def unset(creator, name):
    """`pb env unset` is confirmed with --yes (a destructive change); never raises, it is also the cleanup."""
    creator.pb('env', 'unset', name, '--yes', '--json', timeout=90)


def smoke_step(t, label, device, script, arguments, keys, timeout=900, also=None):
    """One tools/device-smoke check, run as it is on `device`: its exit, status and receipt keys are the step's verdict.
    `also(receipt)` adds assertions on the receipt."""
    with t.step(label, independent=True):
        done = envsmoke.run_staged(device, script, arguments, timeout)
        found = envsmoke.problems(done, keys)
        t.check(not found, f'{script}: ' + '; '.join(found))
        if also:
            also(envsmoke.receipt(done.stdout))


def secret_file(device, name, text):
    """A 0600 file in the device's own workdir (a directory only its user can enter) holding `text`."""
    path = device.path(device.workdir, name)
    device.write(path, text.encode())
    device.sh(f'chmod 600 {path}').ok()
    return path


def smoke_checks(t, creator, target, revokee, teammate, team, member, password):
    """The ENV checks of tools/device-smoke on the creator, whose vault is unlocked: scopes first, then the destructive ones: the team
    scope (revokes its member), revoke and rotation (revokes a machine), the vault lifecycle (its reset deletes the personal
    values); `pb uninstall` of the target follows."""
    with t.setup('password and recovery files, the member\'s vault'):
        password_file = secret_file(creator, 'vault.pw', password)
        recovery_file = creator.path(creator.workdir, 'vault.recovery')  # pb creates it (0600, O_EXCL): it must not exist
        creator.pb('env', 'recovery', '--recovery-file', recovery_file, timeout=120).ok()
        member_password = t.secret('Pw-' + secrets.token_urlsafe(18))
        member_file = secret_file(teammate, 'vault.pw', member_password)
        teammate.pb('env', 'init', '--password-stdin', input=member_password + '\n', timeout=240).ok()
    wrong = 'no-such-machine' if t.broken('scopes-wrong-target') else target.name
    smoke_step(t, 'personal values and per-machine overrides (env_scopes)', creator, 'env_scopes.py',
               [wrong, '--password-file', password_file, '--rotate'], SCOPES_KEYS, 1200)
    with t.step('team ENV scope: grants, roles, rotation, revoke, reset (env_team_scopes)', independent=True):
        done = envsmoke.run_team_scopes(team.id, creator, teammate, password_file, member_file, member.account_id, member.email)
        found = envsmoke.problems(done, TEAM_KEYS)
        t.check(not found, 'env_team_scopes.py: ' + '; '.join(found))
    def newer_fence(found):
        t.check(found.get('fence_after', 0) > found.get('fence_before', 0),
                'the rotation did not move the surviving machine to a newer fence')

    smoke_step(t, 'a revoke leaves the survivors alone and rotation re-seals them (env_revoke_rotation)', creator,
               'env_revoke_rotation.py', [target.name, '--revoke', revokee.machine_id, '--password-file', password_file],
               REVOKE_KEYS, 1200, also=newer_fence)
    unlocked = password_file
    if t.broken('vault-wrong-password'):
        unlocked = secret_file(creator, 'wrong.pw', 'not-the-vault-password')
    smoke_step(t, 'vault lock, password, recovery, remove, resume, reset (env_vault_lifecycle)', creator,
               'env_vault_lifecycle.py', [unlocked, recovery_file], LIFECYCLE_KEYS, 900)
