#!/usr/bin/env python3
"""Windows lifecycle checks on the Windows device, driven from a Linux host over SSH (PowerShell), with Linux test machine as the peer
client. The device is the configured Windows SSH login;
the peer is SMOKE_PEER_SSH, a paired Unix machine of the same account.

  SMOKE_WINDOWS_PASSWORD=... windows_lifecycle.py --expect-version V --windows-install-json FILE CHECK...
  CHECK: install-pair update update-failures update-restart-failure update-disk-full version doctor status service crash availability exec exec-self reset-pair uninstall
  install-pair and update need --build (the new pb.exe already copied to the Windows device); install-pair writes the install receipt to the
  --windows-install-json file. install-pair and reset-pair mint tokens on Linux test machine. Results go to results/windows-lifecycle-<UTC>.json.

Prints one `PASS|FAIL id seconds detail` line per check and exits non-zero on any failure. Never prints tokens,
passwords or file contents.
"""
from results_dir import results_dir
import argparse
import base64
import json
import os
import re
import secrets
import subprocess
import sys
import time

import pairing_lifecycle
import winhost
from collect import run_all
from dev_targets import smoke_value

HERE = os.path.dirname(os.path.abspath(__file__))
SSH = ['-o', 'ConnectTimeout=15', '-o', 'ServerAliveInterval=20', '-o', 'StrictHostKeyChecking=accept-new']
DEVICE = winhost.WindowsDevice()
PB_LINUX = '/usr/local/bin/pb'
PEER = smoke_value('SMOKE_PEER_SSH') or smoke_value('SMOKE_LINUX_SSH')


def doctor_ok(out):
    """`pb doctor --json` output: healthy, or degraded only by the hosted runner's own HTTP.sys holding port 80/443
    (the same exact warning pairing_lifecycle tolerates)."""
    try:
        report = json.loads(out[out.index('{'):])
    except ValueError:
        return False
    report = report.get('data', report)
    if report.get('overall') == 'healthy':
        return True
    problems = [c for c in report.get('checks', []) if c.get('status') in ('fail', 'warning')]
    return report.get('overall') == 'degraded' and bool(problems) and all(pairing_lifecycle.http_sys_port_warning(c) for c in problems)


def home(name):
    return str(DEVICE.home() / name)


def powershell_on_device(script, timeout=180):
    """Run PowerShell on the Windows device; return (returncode, text)."""
    script = "$ProgressPreference='SilentlyContinue'; " + script
    encoded = base64.b64encode(script.encode('utf-16-le')).decode()
    result = subprocess.run([*DEVICE.ssh_prefix(), DEVICE.target, f'powershell -NoProfile -NonInteractive -EncodedCommand {encoded}'],
                            capture_output=True, text=True, timeout=timeout, env=DEVICE.ssh_environment(), stdin=subprocess.DEVNULL)
    text = '\n'.join(line for line in (result.stdout + result.stderr).splitlines() if not line.startswith(('#< CLIXML', '<Objs')))
    return result.returncode, text


def linux(command, timeout=120):
    result = subprocess.run(['ssh', *SSH, '-o', 'BatchMode=yes', PEER, command], capture_output=True, text=True,
                            timeout=timeout, stdin=subprocess.DEVNULL)
    return result.returncode, result.stdout + result.stderr


class Windows:
    def __init__(self, pb):
        self.pb = pb

    def run(self, *args, timeout=180):
        quoted = ' '.join("'" + a.replace("'", "''") + "'" for a in args)
        code, out = powershell_on_device(f"& '{self.pb}' {quoted} 2>&1 | Out-String -Width 220; exit $LASTEXITCODE", timeout)
        return code, out

    def json(self, *args, timeout=180):
        code, out = self.run(*args, '--json', timeout=timeout)
        try:
            return code, json.loads(out[out.index('{'):])
        except ValueError:
            raise RuntimeError(f'{" ".join(args[:2])}: no JSON receipt (rc={code})') from None


def service_pid(name):
    code, out = powershell_on_device(f"$s = Get-CimInstance Win32_Service | Where-Object {{ $_.Name -eq '{name}' }} | Select-Object -First 1; "
                       "\"$($s.Name) $($s.ProcessId) $($s.State)\"")
    found, pid, state = (out.split() + ['', '0', ''])[:3]
    return found, int(pid or 0), state


def wait_for(predicate, seconds, what):
    deadline = time.time() + seconds
    while time.time() < deadline:
        if predicate():
            return
        time.sleep(3)
    raise RuntimeError(f'timed out waiting for {what}')


def enrollment_token(windows_command):
    """The token of `pb machine add --json` windows_command: $env:PB_TOKEN='<token>'; $env:PB_NAME='...'; irm ... | iex."""
    found = re.search(r"PB_TOKEN='([^']+)'", windows_command)
    if not found:
        raise RuntimeError('pb machine add --json windows_command has no PB_TOKEN; the enrollment command format changed')
    return found.group(1)


def enrollment_token_from_add(output):
    """The token of `pb machine add --json` output ({"ok":true,"data":{"windows_command":...}}); garbage fails without echoing it."""
    try:
        envelope = json.loads(output)
        command = envelope['data']['windows_command']
    except (ValueError, KeyError, TypeError):
        raise RuntimeError('pb machine add --json printed no windows_command; the enrollment output format changed') from None
    return enrollment_token(command)


def mint_token(host, alias):
    """Mint an enrollment token on a paired Linux machine, stage it on the Windows device owner-only; return the minting
    account's id, which the elevated pb pair confirms with --yes --account (it never prints the token)."""
    code, out = linux(f'{PB_LINUX} machine add --json --name {alias}') if host == 'linux' else (1, '')
    if code:  # say why; a token must never reach the log
        said = re.sub(r'[A-Za-z0-9]{16,}', '<redacted>', out)[-400:]  # tokens are one long alphanumeric run
        raise RuntimeError(f'could not mint an enrollment token on {host} (exit {code}): {said.strip()}')
    token = enrollment_token_from_add(out)
    code, _ = powershell_on_device(
        f"Set-Content -NoNewline -Path '{TOKEN_FILE}' -Value '{token}'; "
        f"icacls '{TOKEN_FILE}' /setowner $env:USERNAME | Out-Null; "
        f"icacls '{TOKEN_FILE}' /inheritance:r /grant:r \"$($env:USERNAME):F\" 'SYSTEM:F' | Out-Null; "
        f"icacls '{TOKEN_FILE}' /remove Administrators | Out-Null")
    if code:
        raise RuntimeError('could not stage the enrollment token on the Windows device')
    code, out = linux(f'{PB_LINUX} auth status --json')
    if code:
        raise RuntimeError(f'could not read the minting account on {host} (exit {code})')
    return json.loads(out)['data']['account']['id']


def machine_named(machine_id):
    found = re.search(rf'^(\S+)\s.*{re.escape(machine_id)}', linux(f'{PB_LINUX} machine list --all')[1], re.M)
    return found.group(1) if found else None


def pair(win, args):
    """pb pair with a fresh token from the Linux peer; returns when the pair returned and the new machine's id."""
    account = mint_token(args.token_from, args.machine)
    try:
        code, receipt = win.json('pair', '--enrollment-token-file', TOKEN_FILE, '--name', args.machine, '--yes', '--account', account, timeout=420)
        assert code == 0 and receipt.get('ok'), 'pair failed: ' + json.dumps(receipt.get('error', {}))[:200]
    finally:
        powershell_on_device(f"Remove-Item -Force '{TOKEN_FILE}' -ErrorAction SilentlyContinue")
    return time.time(), receipt['data']['machine_id']


def check_install_pair(win, args):
    """F1-01/F1-02 (custom build): the build's own `pb install`, then `pb pair`; online and healthy within 30 s."""
    assert args.build, 'install-pair needs --build <pb.exe on the Windows device>'
    code, out = powershell_on_device(f"& '{args.build}' install --json 2>&1 | Out-String -Width 4000; exit $LASTEXITCODE", 600)
    receipt = json.loads(out[out.index('{'):])
    assert code == 0 and receipt.get('ok'), 'install failed: ' + json.dumps(receipt.get('error', {}))[:200]
    with open(args.windows_install_json, 'w') as saved:
        json.dump(receipt, saved)
    win.pb = receipt['data']['executable']
    paired, machine_id = pair(win, args)
    # Audit C #26: pair returns only once the local daemon serves (the elevated install waits for it), so the first
    # status right after it, with no polling, already says ready.
    status = win.run('status')

    def ready():
        assert status[0] == 0 and 'Daemon: ready' in status[1], 'the daemon was not ready when pair returned: ' + ' '.join(status[1].split())[:100]
    # Independent: a daemon that was not ready at pair return must not hide the online and doctor readings after it.
    run_all(('ready', ready),
            ('online', lambda: wait_for(lambda: re.search(rf'\sonline\s.*{re.escape(machine_id)}', linux(f'{PB_LINUX} machine list --all')[1]), 30, 'the machine online in the account within 30 s of pairing')),
            ('doctor', lambda: wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), max(1, 60 - (time.time() - paired)), 'doctor healthy within 60 s of pairing')))
    args.machine = machine_named(machine_id)  # the pair may suffix a taken name


NET_SECURITY = r'C:\Windows\System32\WindowsPowerShell\v1.0\Modules\NetSecurity'


def check_pair_firewall_failure(win, args):
    """F1-01: a first pair whose firewall step keeps failing ends in a clear, retryable error, never a stuck install;
    after the firewall works again the same pair completes without a new token. Needs an elevated shell (hosted runner)."""
    assert args.build, 'pair-firewall-failure needs --build <pb.exe on the device>'
    code, out = powershell_on_device(f"& '{args.build}' install --json 2>&1 | Out-String -Width 4000; exit $LASTEXITCODE", 600)
    receipt = json.loads(out[out.index('{'):])
    assert code == 0 and receipt.get('ok'), 'install failed: ' + json.dumps(receipt.get('error', {}))[:200]
    win.pb = receipt['data']['executable']
    account = mint_token(args.token_from, args.machine)
    # The firewall cmdlets live in NetSecurity: without it the snapshot fails on every retry like a broken ActiveStore read.
    powershell_on_device(f"Rename-Item -Path '{NET_SECURITY}' -NewName NetSecurity.pbtest")
    try:
        code, receipt = win.json('pair', '--enrollment-token-file', TOKEN_FILE, '--name', args.machine, '--yes', '--account', account, timeout=420)
    finally:
        powershell_on_device(f"Remove-Item -Force '{TOKEN_FILE}' -ErrorAction SilentlyContinue; "
               f"if (Test-Path '{NET_SECURITY}.pbtest') {{ Rename-Item -Path '{NET_SECURITY}.pbtest' -NewName NetSecurity }}")
    assert code != 0 and receipt.get('ok') is False, 'pair succeeded although the firewall step could not run'
    assert receipt['error'].get('message'), 'the failed pair gave no message'
    start_type = powershell_on_device("(Get-Service | Where-Object { $_.Name -eq 'Paperboat' } | Select-Object -First 1).StartType")[1].strip()
    assert start_type != 'Disabled', 'the failed pair left the Paperboat service disabled'
    code, receipt = win.json('pair', '--name', args.machine, timeout=420)
    assert code == 0 and receipt.get('ok'), 'the retry without a token failed: ' + json.dumps(receipt.get('error', {}))[:200]
    machine_id = receipt['data']['machine_id']
    wait_for(lambda: re.search(rf'\sonline\s.*{re.escape(machine_id)}', linux(f'{PB_LINUX} machine list --all')[1]), 60, 'the machine online after the retry')
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 90, 'doctor healthy after the retry')
    args.machine = machine_named(machine_id)


def check_update(win, args):
    """F14-01: pb update --from <newer build> succeeds, reports the new version, and leaves one healthy generation."""
    assert args.build, 'update needs --build <newer pb.exe on the Windows device>'
    code, receipt = win.json('update', '--from', args.build, timeout=600)
    data = receipt.get('data', {})
    assert code == 0 and receipt.get('ok'), 'update failed: ' + json.dumps(receipt.get('error', {}))[:200]
    assert data.get('result') == 'updated' and data.get('to') == args.expect_version, f"update reported {data.get('result')}: {data.get('from')} -> {data.get('to')}"
    check_version(win, args)
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 120, 'doctor healthy after the update')
    count = "(Get-Service | Where-Object { $_.Name -like 'Paperboat*' } | Measure-Object).Count"
    wait_for(lambda: powershell_on_device(count)[1].strip() == '2', 120, 'only the Paperboat and PaperboatSshd services left')


def check_update_failures(win, args):
    """F14-03: a bad, truncated or wrong-platform file is refused and a killed update recovers; the install keeps working."""
    assert args.build and args.wrong_platform, 'update-failures needs --build <good pb.exe> and --wrong-platform <non-Windows pb> on the Windows device'
    original = installed_version(win)
    good_version = installed_version(Windows(args.build))
    work = home('pb-update-fail')

    def healthy(seconds):
        wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), seconds, 'doctor healthy')
        check_exec(win, args)
    powershell_on_device(f"New-Item -ItemType Directory -Force '{work}' | Out-Null; "
           f"$b = New-Object byte[] 4096; (New-Object Random).NextBytes($b); [IO.File]::WriteAllBytes('{work}\\garbage.exe', $b); "
           f"$g = [IO.File]::ReadAllBytes('{args.build}'); [IO.File]::WriteAllBytes('{work}\\truncated.exe', $g[0..([int]($g.Length / 3))]); "
           f"Copy-Item '{args.wrong_platform}' '{work}\\wrong-platform.exe' -Force", 120)
    try:
        for name in ('garbage', 'truncated', 'wrong-platform'):
            code, receipt = win.json('update', '--from', f'{work}\\{name}.exe', timeout=300)
            assert code != 0 and receipt.get('ok') is False, f'{name} update was accepted'
            assert receipt['error'].get('message'), f'{name} update was refused without a message'
            assert installed_version(win) == original, f'{name} update changed the installed version'
            healthy(150)
        # Killed mid-update: the previous or the new version must work afterwards, and a retry completes.
        powershell_on_device(f"$p = Start-Process -FilePath '{win.pb}' -ArgumentList 'update','--from','{args.build}','--force','--json' -PassThru -WindowStyle Hidden; "
               "Start-Sleep 20; taskkill /PID $p.Id /T /F | Out-Null; "
               "Get-Process | Where-Object { $_.Name -like '.pb-elevated-*' } | ForEach-Object { taskkill /PID $_.Id /T /F | Out-Null }", 120)
        healthy(300)
        after_kill = installed_version(win)
        assert after_kill in (original, good_version), f'a killed update left version {after_kill}'
        deadline = time.time() + 180
        while True:
            code, receipt = win.json('update', '--from', args.build, timeout=600)
            # the kill took only the command: the service may have finished the update it was given
            if code == 0 or 'not newer' in receipt.get('error', {}).get('message', '') and installed_version(win) == good_version:
                break
            busy = receipt.get('error', {}).get('code') == 'update_busy'
            assert busy and time.time() < deadline, 'the retried update failed: ' + json.dumps(receipt.get('error', {}))[:200]
            time.sleep(5)
        healthy(300)
        assert installed_version(win) == good_version, 'the retried update did not install the good build'
    finally:
        powershell_on_device(f"Remove-Item -Recurse -Force '{work}' -ErrorAction SilentlyContinue")


def update_json(out):
    """The JSON receipt `pb update --json` printed, parsed from the last line that starts one."""
    return json.loads(out[out.index('{"schema_version"'):])


def paperboat_temp_leftovers():
    code, out = powershell_on_device("Get-ChildItem $env:TEMP -Force | Where-Object { $_.Name -like '.pb-elevated-*' -or $_.Name -like 'paperboat-update-*' } | ForEach-Object Name")
    return out.split()


def sha256_of(path):
    return powershell_on_device(f"(Get-FileHash '{path}' -Algorithm SHA256).Hash")[1].strip()


def check_update_restart_failure(win, args):
    """F14-03 failed restart: the new version's host child is killed as it starts, after the old one was stopped.

    The update ends with update_rolled_back and a plain message, the old version runs again (doctor healthy, exec works,
    pb.exe is the old file, no staged file left), and a clean retry installs it."""
    assert args.build, 'update-restart-failure needs --build <good pb.exe> on the Windows device'
    original = installed_version(win)
    good_version = installed_version(Windows(args.build))
    assert original != good_version, 'the installed build and --build are the same version'
    # The kill is aimed only while the installed file is the new build, so the restored version runs untouched.
    script = (f"$sha = (Get-FileHash '{args.build}' -Algorithm SHA256).Hash; "
              "$job = Start-Job -ScriptBlock { param($sha, $pb) while ($true) { "
              "if ((Get-FileHash $pb -ErrorAction SilentlyContinue).Hash -eq $sha) { "
              "Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -eq $pb -and $_.CommandLine -like '*daemon __host*' } | "
              "ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue } }; "
              f"Start-Sleep -Milliseconds 200 }} }} -ArgumentList $sha, '{win.pb}'; "
              f"try {{ & '{win.pb}' update --from '{args.build}' --json 2>&1 | Out-String -Width 4000 }} finally {{ Stop-Job $job; Remove-Job $job -Force }}")
    code, out = powershell_on_device(script, 900)
    receipt = update_json(out)
    error = receipt.get('error', {})
    assert receipt.get('ok') is False and error.get('code') == 'update_rolled_back', 'the failed restart was reported as: ' + json.dumps(error)[:300]
    assert 'previous version was restored' in error.get('message', '') and error.get('state_changed') is False, json.dumps(error)[:300]
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 240, 'doctor healthy after the failed restart')
    check_exec(win, args)
    assert installed_version(win) == original, 'the failed restart changed the installed version'
    assert sha256_of(win.pb) != sha256_of(args.build), 'pb.exe is still the failed version'
    assert not staged_files(win), 'the failed version left a staged file: ' + ' '.join(staged_files(win))
    code, receipt = win.json('update', '--from', args.build, timeout=900)
    assert code == 0 and receipt.get('ok'), 'the retried update failed: ' + json.dumps(receipt.get('error', {}))[:200]
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 240, 'doctor healthy after the retried update')
    assert installed_version(win) == good_version, 'the retried update did not install the build'


def staged_files(win):
    """An update's staged copy beside pb.exe (rootupdate stagePattern)."""
    return powershell_on_device(f"Get-ChildItem (Split-Path '{win.pb}') -Force -Filter '.pb.new-*' | ForEach-Object Name")[1].split()


def check_update_disk_full(win, args):
    """F14-03 disk full: the system disk has room for half the build (the staged copy does not fit) and for one and a half
    (the copy kept for a rollback does not). Each ends with insufficient_disk_space and a message naming the disk, nothing
    changed (version, doctor, exec, no temporary or staged copy left), and a retry with space works."""
    assert args.build, 'update-disk-full needs --build <good pb.exe> on the Windows device'
    original = installed_version(win)
    size_mb = int(powershell_on_device(f"[math]::Ceiling((Get-Item '{args.build}').Length / 1MB)")[1].strip())
    fill = 'C:\\pb-fill.bin'
    for free_mb in (size_mb // 2, size_mb + size_mb // 2):
        script = (f"$fill = '{fill}'; $size = (Get-PSDrive C).Free - {free_mb}MB; "
                  f"try {{ fsutil file createnew $fill $size | Out-Null; & '{win.pb}' update --from '{args.build}' --json 2>&1 | Out-String -Width 4000 }} "
                  "finally { Remove-Item $fill -Force -ErrorAction SilentlyContinue }")
        code, out = powershell_on_device(script, 900)
        error = update_json(out).get('error', {})
        assert error.get('code') == 'insufficient_disk_space' and error.get('state_changed') is False, f'{free_mb} MB free: ' + json.dumps(error)[:300]
        assert 'not enough free disk space' in error.get('message', ''), f'{free_mb} MB free: message ' + error.get('message', '')[:200]
        wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 240, 'doctor healthy after the full disk')
        check_exec(win, args)
        assert installed_version(win) == original, f'{free_mb} MB free changed the installed version'
        left = paperboat_temp_leftovers() + staged_files(win)
        assert not left, f'{free_mb} MB free left temporary copies: ' + ' '.join(left)
    code, receipt = win.json('update', '--from', args.build, timeout=900)
    assert code == 0 and receipt.get('ok'), 'the update with space failed: ' + json.dumps(receipt.get('error', {}))[:200]


def check_uninstall_after_failed_update(win, args):
    """F1-09: an uninstall after an update killed mid-way (candidate record and install log left) removes everything."""
    assert args.build, 'uninstall-after-failed-update needs --build <good pb.exe> on the Windows device'
    powershell_on_device(f"$p = Start-Process -FilePath '{win.pb}' -ArgumentList 'update','--from','{args.build}','--force','--json' -PassThru -WindowStyle Hidden; "
           "Start-Sleep 20; taskkill /PID $p.Id /T /F | Out-Null; "
           "Get-Process | Where-Object { $_.Name -like '.pb-elevated-*' } | ForEach-Object { taskkill /PID $_.Id /T /F | Out-Null }", 120)
    # Not healed: the uninstall starts from the half-updated state.
    return check_uninstall(win, args)


def installed_version(win):
    code, out = win.run('--version', '--json')
    return json.loads(out[out.index('{'):])['data']['version']


def check_version(win, args):
    code, out = win.run('--version')
    assert args.expect_version in out, 'version differs: ' + out.strip().splitlines()[-1][:80]


def check_doctor(win, args):
    out = win.run('doctor', '--json')[1]
    assert doctor_ok(out), out[-400:]


def check_status(win, args):
    code, out = win.run('status')
    assert code == 0 and 'Daemon: ready' in out, f'status rc={code}: ' + ' '.join(out.split())[:100]


def uninstall(pb):
    """pb uninstall, waited out: Windows ends it in a helper after the command returned."""
    code, receipt = pb.json('uninstall', '--yes', timeout=600)
    assert code == 0 and receipt.get('ok'), f'uninstall rc={code}: ' + json.dumps(receipt.get('error', {}))[:200]
    status = receipt.get('data', {}).get('completion_status_path')
    if status:
        done = lambda: re.search(r'"state"\s*:\s*"completed"', powershell_on_device(f"Get-Content -Raw -ErrorAction SilentlyContinue '{status}'")[1])
        wait_for(done, 360, 'the uninstall helper to finish')


def check_service(win, args):
    """C013-C019: status, stop, start, restart; then the service removed with pb uninstall and installed with pb install
    (each twice: both are idempotent), this computer added again, doctor healthy."""
    def state(pb):
        return pb.run('daemon', 'status')[1].strip().lower()
    for action, expected in (('stop', 'stopped'), ('start', 'running'), ('restart', 'running')):
        code, out = win.run('daemon', action)
        assert code == 0, f'service {action} rc={code}: {out.strip()[:120]}'
        wait_for(lambda: expected in state(win), 60, f'service {action} -> {expected} (now: {state(win)[:60]})')
    spare = Windows(str(home('pb-reinstall.exe')))  # pb uninstall removes the installed pb.exe
    code, out = powershell_on_device(f"Copy-Item '{win.pb}' '{spare.pb}' -Force")
    assert code == 0, 'could not keep a copy of pb.exe: ' + out.strip()[-200:]
    try:
        uninstall(spare)
        uninstall(spare)
        wait_for(lambda: 'not-installed' in state(spare), 60, f'pb uninstall -> not-installed (now: {state(spare)[:60]})')
        # a command that needs the daemon fails, names the command that brings it back and does not bring it back itself
        code, out = spare.run('doctor')
        assert code != 0 and 'pb install' in out, f'doctor without the daemon service rc={code}: {out.strip()[:120]}'
        assert 'not-installed' in state(spare), 'doctor recreated the uninstalled daemon service'
    finally:  # leave a working, paired machine even when a step fails
        for _ in range(2):
            code, receipt = spare.json('install', timeout=600)
            assert code == 0 and receipt.get('ok'), 'install failed: ' + json.dumps(receipt.get('error', {}))[:200]
        win.pb = receipt['data']['executable']
        with open(args.windows_install_json, 'w') as saved:
            json.dump(receipt, saved)
        _, machine_id = pair(win, args)
        args.machine = machine_named(machine_id)
        powershell_on_device(f"Remove-Item -Force '{spare.pb}' -ErrorAction SilentlyContinue")
    wait_for(lambda: 'running' in state(win), 60, f'pb install -> running (now: {state(win)[:60]})')
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 120, 'doctor healthy after the reinstall')


def check_crash(win, args):
    """F1-11: kill the daemon service process; the service manager restarts it and doctor is healthy again."""
    name, pid, _ = service_pid('Paperboat')
    assert pid, 'the Paperboat service has no process'
    powershell_on_device(f'Stop-Process -Id {pid} -Force')
    wait_for(lambda: service_pid('Paperboat')[1] not in (0, pid), 120, 'the Paperboat service to restart under a new process')
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 120, 'doctor healthy after the crash')


def check_availability(win, args):
    """F2-06 / C032: keep-awake then allow-sleep from the CLI show up as a Windows power request on the device."""
    def keep_awake_requested():
        return 'paperboat' in powershell_on_device('powercfg /requests | Out-String')[1].lower()

    def set_mode(mode):
        code, out = linux(f'{PB_LINUX} machine availability {args.machine} --mode {mode} --json')
        assert code == 0, f'availability {mode}: {out.strip()[:140]}'
    for mode, wanted in (('keep-awake', True), ('allow-sleep', False)):
        set_mode(mode)
        wait_for(lambda: keep_awake_requested() == wanted, 90, f'powercfg request present={wanted} after {mode}')


def check_exec(win, args):
    marker = 'pbwin-' + secrets.token_hex(4)
    code, out = linux(f"{PB_LINUX} exec {args.machine} -- cmd /c echo {marker}")
    # The marker alone on a line: an error that quotes the command line contains it too.
    assert code == 0 and marker in out.replace('\r', '').split('\n'), f'exec rc={code}: {out.strip()[-120:]}'


def check_exec_self(win, args):
    """pb exec run on Windows (to this machine itself)."""
    marker = 'pbself-' + secrets.token_hex(4)
    code, out = win.run('exec', args.machine, '--', 'cmd', '/c', 'echo', marker, timeout=90)
    assert code == 0 and marker in out, f'exec on Windows rc={code}: {" ".join(out.split())[-140:]}'


def check_reset_pair(win, args):
    """F1-10: pb reset + pair with a new token on the same machine; the old record is replaced; doctor healthy."""
    old_id = json.loads(powershell_on_device(r"Get-Content -Raw (Join-Path $env:LOCALAPPDATA 'Paperboat\runtime\machine-registration.json')")[1])['machine_id']
    account = mint_token(args.token_from, args.machine)
    host = powershell_on_device('hostname')[1].strip()
    try:
        code, receipt = win.json('reset', '--yes', '--enrollment-token-file', TOKEN_FILE, timeout=300)
        assert code == 0 and receipt.get('data', {}).get('reset'), 'reset failed: ' + json.dumps(receipt.get('error', {}))[:160]
        code, receipt = win.json('pair', '--enrollment-token-file', TOKEN_FILE, '--name', args.machine, '--yes', '--account', account, timeout=420)
        assert code == 0 and receipt.get('ok'), 'pair failed: ' + json.dumps(receipt.get('error', {}))[:200]
    finally:
        powershell_on_device(f"Remove-Item -Force '{TOKEN_FILE}' -ErrorAction SilentlyContinue")
    machine_id = receipt['data']['machine_id']
    wait_for(lambda: doctor_ok(win.run('doctor', '--json')[1]), 180, 'doctor healthy after re-pair')
    wait_for(lambda: re.search(rf'\sonline\s.*{re.escape(machine_id)}', linux(f'{PB_LINUX} machine list')[1]), 120, 'the new machine record online in the account')
    args.machine = machine_named(machine_id)  # the pair may suffix a taken name
    assert machine_id != old_id and machine_named(old_id) is None, 'the old machine record is still in the account after re-pair'


def check_uninstall(win, args):
    """F1-09: pb uninstall removes everything: the Windows inventory finds nothing left."""
    host = powershell_on_device('hostname')[1].strip()
    code, out = win.run('uninstall', '--yes', timeout=600)
    assert code == 0, f'uninstall rc={code}: {out.strip()[-200:]}'
    # The uninstall hands the removal to a helper that outlives the command (services stop after it returns).
    deadline = time.time() + 240
    while True:
        try:
            return inventory(args)
        except AssertionError:
            if time.time() > deadline:
                raise
            time.sleep(10)


def inventory(args):
    script = open(os.path.join(HERE, 'uninstall_inventory_windows.ps1')).read()
    path = DEVICE.home() / 'pb-inventory.ps1'
    path.write_text(script)
    code, out = powershell_on_device(f"powershell -NoProfile -ExecutionPolicy Bypass -File '{path}'; exit $LASTEXITCODE", 300)
    path.unlink()
    assert code == 0 and 'inventory: clean' in out, 'leftovers: ' + ' | '.join(l for l in out.splitlines() if l.startswith('leftover'))[:400]


CHECKS = {'install-pair': check_install_pair, 'pair-firewall-failure': check_pair_firewall_failure, 'update': check_update, 'update-failures': check_update_failures, 'update-restart-failure': check_update_restart_failure, 'update-disk-full': check_update_disk_full, 'exec-self': check_exec_self, 'version': check_version, 'doctor': check_doctor, 'status': check_status, 'service': check_service, 'crash': check_crash,
          'availability': check_availability, 'exec': check_exec, 'reset-pair': check_reset_pair, 'uninstall': check_uninstall, 'uninstall-after-failed-update': check_uninstall_after_failed_update}


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--expect-version', required=True)
    parser.add_argument('--windows-install-json', required=True)
    parser.add_argument('--machine', default=smoke_value('SMOKE_WINDOWS_NAME', 'windows'), help='machine name in the account')
    parser.add_argument('--token-from', default='linux')
    parser.add_argument('--build', help='path on the Windows device of the pb.exe to install (install-pair)')
    parser.add_argument('--wrong-platform', help='path on the Windows device of a pb built for another OS (update-failures)')
    parser.add_argument('checks', nargs='+', choices=sorted(CHECKS))
    args = parser.parse_args()
    if not DEVICE.target or not PEER:
        sys.exit('configure the Windows and Linux SSH targets')
    global TOKEN_FILE  # owner-only token file the pairing commands read (removed after use)
    TOKEN_FILE = home('pbtok.txt')
    from install_path import windows_executable
    win = Windows(None if args.checks[0] == 'install-pair' else windows_executable(json.load(open(args.windows_install_json))))
    failed, rows = False, []
    for name in args.checks:
        started = time.time()
        try:
            CHECKS[name](win, args)
            status, detail = 'PASS', ''
        except (AssertionError, RuntimeError, subprocess.SubprocessError) as error:
            status, detail, failed = 'FAIL', str(error), True
        print(f'{status} windows:{name} {time.time() - started:.0f}s {detail}', flush=True)
        rows.append({'id': f'windows:{name}', 'status': status, 'seconds': round(time.time() - started), 'detail': detail})
    results = results_dir(__file__)
    os.makedirs(results, exist_ok=True)
    result = os.path.join(results, time.strftime('windows-lifecycle-%Y%m%dT%H%M%SZ.json', time.gmtime()))
    with open(result, 'w') as saved:
        json.dump({'version': args.expect_version, 'device': DEVICE.target, 'results': rows}, saved, indent=1)
    print('results:', os.path.relpath(result, os.path.dirname(HERE)))
    sys.exit(1 if failed else 0)


if __name__ == '__main__':
    main()
