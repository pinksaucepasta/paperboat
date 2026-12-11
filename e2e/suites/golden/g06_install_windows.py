"""G-06: install on Windows, set the computer up, services run without any console window."""
import json
import os
import re
import subprocess
import sys

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, one_pb
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common, daemon_start, lifecycle

SSHD = 'PaperboatSshd'  # windowsopenssh.ServiceName (cli/internal/windowsopenssh/provision.go)
HELPER_DONE = 420  # the uninstall helper's own bound is HELPER_LIMIT (platforms/windows.py) plus one poll round


def device_tool(t, device, script, args, extra=None, timeout=900):
    """One of the existing Windows desktop checks (tools/device-smoke), pointed at this cell's runner."""
    environment = dict(os.environ, SMOKE_WINDOWS_SSH=device.host.alias, SMOKE_WINDOWS_PASSWORD='', **(extra or {}))
    done = subprocess.run([sys.executable, str(config.DEVICE_SMOKE / script), *args], capture_output=True, text=True,
                          timeout=timeout, env=environment, cwd=config.DEVICE_SMOKE, stdin=subprocess.DEVNULL, check=False)
    output = (done.stdout + done.stderr)[-2500:]
    t.log(f'{script} {" ".join(args[:3])} exit={done.returncode}\n{output}')
    return done.returncode, output


def no_console_window(t, device, executable, arguments):
    """F1-13, watched on the signed-in desktop (ssh itself cannot see it); a control window proves the watcher sees."""
    code, output = device_tool(t, device, 'windows_console_flash.py', ['exec', executable, *arguments],
                               {'VIA_EXPLORER': '1', 'FLASH_SECONDS': '20'})
    if code == 0:
        return
    if 'windows opened by' in output or ('exited' in output and 'blind' not in output and 'detector' not in output):
        raise V.CheckFailed(f'pb {" ".join(arguments)} on the desktop: {output[-900:]}')
    raise V.SetupError(f'the desktop window watcher did not run: {output[-900:]}')


# ---- PaperboatSshd sabotage/restore (doctor's managed_ssh check, windowsServiceState)

def managed_ssh_check(report):
    """The managed_ssh check in a `pb doctor --json` report ({} when doctor printed none)."""
    return next((check for check in report.get('checks', []) if check.get('code') == 'managed_ssh'), {})


def sshd_entry(device):
    return device.service_manager_state().get(SSHD)


def start_sshd(t, device):
    device.sh(f"Start-Service -Name '{SSHD}'", timeout=120).ok()
    t.wait_until(lambda: (sshd_entry(device) or {}).get('state') == 'Running', 60,
                 f'{SSHD} running again', interval=2)


def stop_sshd(t, device):
    device.sh(f"if (Get-Service -Name '{SSHD}' -ErrorAction SilentlyContinue) {{ Stop-Service -Force -Name '{SSHD}' }}",
              timeout=120).ok()
    t.wait_until(lambda: (sshd_entry(device) or {}).get('state') == 'Stopped', 60,
                 f'{SSHD} stopped', interval=2)


def delete_sshd(t, device):
    stop_sshd(t, device)
    device.sh(f"sc.exe delete '{SSHD}' | Out-Null; exit 0", timeout=120).ok()
    t.wait_until(lambda: sshd_entry(device) is None, 60, f'{SSHD} deleted', interval=2)


def repair_sshd(t, device):
    """`pb doctor --repair` reinstalls a missing PaperboatSshd (RepairWindowsSSHD); the service running is the proof."""
    done = device.pb('doctor', '--repair', '--json', timeout=600)
    t.log(f'pb doctor --repair exit={done.code}\n{(done.stdout + done.stderr)[-1200:]}')
    t.wait_until(lambda: (sshd_entry(device) or {}).get('state') == 'Running', 180,
                 f'{SSHD} running after pb doctor --repair', interval=3)


def restore_sshd(t, device):
    """Cleanup: PaperboatSshd back, running, whichever of stopped/deleted the step left it in."""
    entry = sshd_entry(device)
    if entry is None:
        repair_sshd(t, device)
    elif entry['state'] != 'Running':
        start_sshd(t, device)


def restart_paperboat_service(t, device):
    device.sh("Restart-Service -Name 'Paperboat' -Force", timeout=300).ok()


# ---- the named refusal (serviceLoginUser answers while the service runs)

def named_refusal_problem(code, output, operator):
    """Why a second user's `pb status` is not the named refusal adminclient.OtherAccountMessage(operator), or ''."""
    if one_pb.CRASH.search(output):
        return 'crashed'
    if code is None:
        return 'pb did not start'
    if code == 124:
        return 'no answer within the bound'
    if code == 0:
        return 'was not refused'
    said = output.lower()
    if 'another account' in said:
        return 'is the unnamed refusal although the Paperboat service is running'
    if 'used by' not in said:
        return 'does not say the computer is used by its operator'
    if operator.lower() not in said:
        return f'does not name the operator {operator}'
    return ''


# ---- sessions (the logged-out S4U fallback needs proof no session for the login user exists)

def qwinsta_session(output, username):
    """The session id qwinsta lists for username (the token after the name), or None when it lists none."""
    for line in output.splitlines():
        tokens = line.split()
        for index, token in enumerate(tokens):
            if token.lower() == username.lower() and index + 1 < len(tokens) and tokens[index + 1].isdigit():
                return int(tokens[index + 1])
    return None


# ---- pb inside a job object (createProcessForRun's breakaway cases)

JOBRUN_CSHARP = r'''
using System;
using System.Runtime.InteropServices;
public static class PbJobRun {
  [DllImport("kernel32.dll", SetLastError=true)] static extern IntPtr CreateJobObject(IntPtr a, string n);
  [DllImport("kernel32.dll", SetLastError=true)] static extern bool SetInformationJobObject(IntPtr h, int cls, IntPtr ptr, uint len);
  [DllImport("kernel32.dll", SetLastError=true, CharSet=CharSet.Unicode)] static extern IntPtr CreateFile(string name, uint access, uint share, ref SECURITY_ATTRIBUTES sa, uint creation, uint flags, IntPtr tmpl);
  [DllImport("kernel32.dll", SetLastError=true, CharSet=CharSet.Unicode)] static extern bool CreateProcess(string app, string cmd, IntPtr pa, IntPtr ka, bool inherit, uint flags, IntPtr env, string cwd, ref STARTUPINFO si, out PROCESS_INFORMATION pi);
  [DllImport("kernel32.dll", SetLastError=true)] static extern bool AssignProcessToJobObject(IntPtr job, IntPtr proc);
  [DllImport("kernel32.dll", SetLastError=true)] static extern uint ResumeThread(IntPtr t);
  [DllImport("kernel32.dll", SetLastError=true)] static extern uint WaitForSingleObject(IntPtr h, uint ms);
  [DllImport("kernel32.dll", SetLastError=true)] static extern bool GetExitCodeProcess(IntPtr p, out uint code);
  [DllImport("kernel32.dll")] static extern bool CloseHandle(IntPtr h);
  const uint CREATE_SUSPENDED = 4;
  const uint LIMIT_BREAKAWAY_OK = 0x00000800;
  const uint LIMIT_KILL_ON_JOB_CLOSE = 0x00002000;
  const uint GENERIC_READ = 0x80000000, GENERIC_WRITE = 0x40000000;
  const uint STARTF_USESTDHANDLES = 0x00000100;
  [StructLayout(LayoutKind.Sequential)] struct IO_COUNTERS { public ulong a, b, c, d, e, f; }
  [StructLayout(LayoutKind.Sequential)] struct BASIC_LIMIT { public long pput, pjput; public uint flags; public UIntPtr minws, maxws; public uint apl; public UIntPtr affinity; public uint pri, sched; }
  [StructLayout(LayoutKind.Sequential)] struct EXT_LIMIT { public BASIC_LIMIT basic; public IO_COUNTERS io; public UIntPtr pml, jml, ppml, pjml; }
  [StructLayout(LayoutKind.Sequential, CharSet=CharSet.Unicode)] struct STARTUPINFO { public int cb; public string res, desktop, title; public int x, y, xs, ys, xc, yc, fill, flags; public short show, reserved2; public IntPtr reserved3, sin, sout, serr; }
  [StructLayout(LayoutKind.Sequential)] struct PROCESS_INFORMATION { public IntPtr proc, thread; public uint pid, tid; }
  [StructLayout(LayoutKind.Sequential, CharSet=CharSet.Unicode)] struct SECURITY_ATTRIBUTES { public int len; public IntPtr desc; [MarshalAs(UnmanagedType.Bool)] public bool inherit; }
  static void Fail(string what) { throw new System.ComponentModel.Win32Exception(Marshal.GetLastWin32Error(), what); }
  static IntPtr File(string name, uint access) {
    var sa = new SECURITY_ATTRIBUTES(); sa.len = Marshal.SizeOf(typeof(SECURITY_ATTRIBUTES)); sa.inherit = true;
    IntPtr h = CreateFile(name, access, 3, ref sa, 2, 0, IntPtr.Zero);
    if (h == IntPtr.Zero || h == new IntPtr(-1)) Fail("CreateFile " + name);
    return h;
  }
  // mode restricted: a job that forbids breakaway. mode breakaway: kill-on-close job that allows it.
  // The job handle is closed before returning, so anything still in the job dies as this returns.
  public static int Run(string mode, string exe, string args, string cwd, string outPath, string errPath) {
    IntPtr job = CreateJobObject(IntPtr.Zero, null);
    if (job == IntPtr.Zero) Fail("CreateJobObject");
    var info = new EXT_LIMIT();
    info.basic.flags = LIMIT_KILL_ON_JOB_CLOSE | (mode == "breakaway" ? LIMIT_BREAKAWAY_OK : 0);
    int size = Marshal.SizeOf(typeof(EXT_LIMIT));
    IntPtr ptr = Marshal.AllocHGlobal(size);
    Marshal.StructureToPtr(info, ptr, false);
    bool ok = SetInformationJobObject(job, 9, ptr, (uint)size);
    int err = Marshal.GetLastWin32Error();
    Marshal.FreeHGlobal(ptr);
    if (!ok) { CloseHandle(job); throw new System.ComponentModel.Win32Exception(err, "SetInformationJobObject"); }
    IntPtr hin = File("NUL", GENERIC_READ), hout = File(outPath, GENERIC_WRITE), herr = File(errPath, GENERIC_WRITE);
    var si = new STARTUPINFO();
    si.cb = Marshal.SizeOf(typeof(STARTUPINFO)); si.flags = STARTF_USESTDHANDLES; si.sin = hin; si.sout = hout; si.serr = herr;
    PROCESS_INFORMATION pi;
    bool started = CreateProcess(null, "\"" + exe + "\" " + args, IntPtr.Zero, IntPtr.Zero, true, CREATE_SUSPENDED, IntPtr.Zero, cwd, ref si, out pi);
    if (!started) Fail("CreateProcess pb");
    if (!AssignProcessToJobObject(job, pi.proc)) Fail("AssignProcessToJobObject pb");
    ResumeThread(pi.thread);
    WaitForSingleObject(pi.proc, 0xFFFFFFFF);
    uint code;
    GetExitCodeProcess(pi.proc, out code);
    CloseHandle(pi.thread); CloseHandle(pi.proc); CloseHandle(hin); CloseHandle(hout); CloseHandle(herr);
    CloseHandle(job);
    return (int)code;
  }
}
'''

JOBRUN_PS = ("$ErrorActionPreference = 'Stop'\n"
             "Add-Type -TypeDefinition @'\n" + JOBRUN_CSHARP + "'@ -Language CSharp\n"
             "try {\n"
             "  $code = [PbJobRun]::Run($Mode, $Exe, $ArgLine, $Cwd, $Out, $Err)\n"
             "  \"jobrun exit $code\"\n"
             "} catch { \"jobrun failed: $($_.Exception.Message)\"; \"jobrun exit -1\" }\n")

JOBRUN_EXIT = re.compile(r'jobrun exit (-?\d+)')


def jobrun_uninstall(t, device, mode):
    """`pb uninstall` started inside a fresh job (jobrun.ps1), the job closed when pb exits. -> (exit, pb's output)"""
    script = device.path(device.workdir, f'jobrun-{mode}.ps1')
    device.write(script, JOBRUN_PS.encode())
    out = device.path(device.workdir, f'uninstall-{mode}.out')
    hostname = device.sh('[System.Net.Dns]::GetHostName()', timeout=60).ok().stdout.strip()
    arguments = f'uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname {hostname} --json'
    done = device.sh(f"& '{script}' -Mode {mode} -Exe '{device.pb_path}' -ArgLine '{arguments}' "
                     f"-Cwd '{device.workdir}' -Out '{out}' -Err '{out}.err'", timeout=900)
    found = JOBRUN_EXIT.search(done.stdout)
    t.check(found, f'the job launcher did not run ({mode}): {done.output[-900:]}')
    text = ''
    for path in (out, out + '.err'):
        try:
            text += device.read(path).decode('utf-8', 'replace')
        except Exception:
            pass
    t.log(f'pb uninstall in job ({mode}) exit={found.group(1)}\n{text[-1500:]}')
    return int(found.group(1)), text


def helper_status(device, path):
    """The uninstall helper's status.json state ('' when unreadable or not yet written)."""
    try:
        return str(json.loads(device.read(path).decode('utf-8', 'replace')).get('state') or '')
    except Exception:
        return ''


@golden('G-06', title='Windows: install, pb setup, services running, no console window', platforms=(P.WINDOWS,),
        asserts=['pb install without administrator rights is refused, naming administrator and pb install, and installs nothing',
                 'pb install places pb and reports the build under test', 'pb setup --name adds this computer',
                 'the Paperboat services are running and start automatically; pb service status says running',
                 'pb setup prepared OpenSSH: the recorded SSH port is listening',
                 'restarting the service from the signed-in desktop opens no console window (F1-13)',
                 'pb doctor is clean and the account sees the machine Online',
                 'pb doctor warns managed_ssh when PaperboatSshd is stopped (installed but not running, fix pb doctor --repair) '
                 'and fails it when the service is deleted (missing); pb doctor --repair restores PaperboatSshd running',
                 'one pb per computer (F23-01): the operator uses it elevated; a second OS user without administrator rights '
                 'is refused with who to ask, with no second install, enrollment or machine record, no hang or crash',
                 'with the Paperboat service running, that refusal names the operator: it is the serviceLoginUser branch '
                 '(the named sentence, not the unnamed one)',
                 'pb daemon start brings a stopped daemon back Online with its host child running, and run again says it already runs and leaves the same host child process',
                 'signed out (no session for the login user), pb service restart brings the host child up by S4U logon '
                 '(the enrolledSessionToken fallback) with a new host child, and the machine is Online',
                 'pb uninstall from a terminal in a restricted job is refused with the restricted-job administrator-helper '
                 'message and uninstalls nothing (createProcessForRun breakaway denied)',
                 'pb uninstall from a kill-on-close job: the elevated cleanup helper outlives the closed job and completes'],
        timeout=3300, needs=['account', 'devices:1'],
        breaks={'service-stopped': 'the daemon service is stopped after setup',
                'sshd-stopped': 'PaperboatSshd is stopped before pb doctor clean, so managed_ssh must warn and clean doctor must fail',
                'sshd-deleted': 'PaperboatSshd is deleted before pb doctor clean, so managed_ssh must fail and clean doctor must fail',
                'operator-unnamed': 'the Paperboat service is stopped before the second user asks, so the refusal is unnamed and the named step must fail'})
def run(t):
    account = t.account()
    device = t.device('machine')
    with t.setup('copy the build under test to the device'):
        staged = device.stage_build(build.manifest())
        version = manifest_version(build.manifest())
        t.note('install', 'build')
        t.cleanup(lambda: device.sh(f"Remove-Item -Force -ErrorAction SilentlyContinue '{staged}'"), 'remove the copied build')
    name = t.unique('g06')
    with t.setup('a copy named pb.exe for the standard-user check'):
        folder = device.path(device.workdir, 'nonadmin')
        named = device.path(folder, 'pb.exe')
        device.sh(f"New-Item -ItemType Directory -Force -Path '{folder}' | Out-Null; Copy-Item -LiteralPath '{staged}' -Destination '{named}'",
                  timeout=180).ok()

    with t.step('a non-administrator is refused with the fix'):
        code, output = device_tool(t, device, 'nonadmin_install.py', [], {'PB_SMOKE_WINDOWS_PB': named}, timeout=600)
        if code and 'refusal' not in output:
            raise V.SetupError(f'the standard-user check did not run: {output[-900:]}')
        t.equal(code, 0, f'non-administrator install ({output[-900:]})')

    with t.step('pb install'):
        result = device.run_exe(staged, ['install', '--json'], timeout=900, shown='pb-new.exe install --json')
        t.equal(result.code, 0, f'pb install exit ({result.output[-1500:]})')
        device.installed()  # from here cleanup holds `pb uninstall` to account
        receipt = common.payload(common.document(result.stdout))
        executable = receipt.get('executable', '')
        t.check(executable.lower().endswith('pb.exe') and device.exists(executable), f'no installed executable: {receipt}')
        t.equal(receipt.get('version'), version, 'installed version')
        device.pb_path = executable
        lifecycle.expect_version(t, device, version)

    with t.step('pb login'):
        common.sign_in(t, device, account)

    with t.step('pb setup --name'):
        data = common.pb_json(t, device, 'setup', '--name', name, '--json', timeout=900)
        machine = data.get('machine') or {}
        t.equal(machine.get('alias'), name, 'machine name after pb setup')
        device.name, device.machine_id = name, machine.get('id', '')

    with t.step('OpenSSH is prepared'):
        port = (machine.get('ssh') or {}).get('port')
        t.check(port, f'pb setup recorded no SSH port: {sorted(machine)}')
        listening = device.sh(f'if (Get-NetTCPConnection -State Listen -LocalPort {int(port)} -ErrorAction SilentlyContinue) '
                              '{ exit 0 } else { exit 1 }', timeout=90)
        t.equal(listening.code, 0, f'nothing listens on the SSH port {port}')

    with t.step('restart from the desktop opens no console window'):
        no_console_window(t, device, device.pb_path, ['service', 'restart', '--json'])

    if t.broken('service-stopped'):
        device.daemon_stop()
    sshd_stopped, sshd_deleted = t.broken('sshd-stopped'), t.broken('sshd-deleted')
    if sshd_stopped or sshd_deleted:
        t.cleanup(lambda: restore_sshd(t, device), f'restore {SSHD} after the sabotage')
        if sshd_stopped:
            stop_sshd(t, device)
        else:
            delete_sshd(t, device)

    with t.step('services running'):
        lifecycle.service_running(t, device)
        services = device.service_manager_state()
        daemons = {k: v for k, v in services.items() if k == 'Paperboat'}
        t.check(daemons, f'no Paperboat service: {sorted(services)}')
        stopped = {k: v['state'] for k, v in services.items() if v['state'] != 'Running' and v['start'] == 'Auto'}
        t.check(not stopped, f'automatic Paperboat services that are not running: {stopped}')
        t.check(all(v['start'] == 'Auto' for v in daemons.values()), f'the daemon does not start automatically: {daemons}')

    with t.step('pb doctor clean', independent=True):
        lifecycle.clean_doctor(t, device)

    with t.step('pb doctor warns managed_ssh when PaperboatSshd is stopped', independent=True):
        t.cleanup(lambda: restore_sshd(t, device), f'restart {SSHD}')
        stop_sshd(t, device)
        check = managed_ssh_check(lifecycle.doctor(device)[0])
        t.equal(check.get('status'), 'warning', f'managed_ssh with {SSHD} stopped: {check}')
        t.check('not running' in check.get('summary', ''), f'managed_ssh summary: {check}')
        t.check('pb doctor --repair' in (check.get('recovery', '') + check.get('fix', '')), f'managed_ssh fix: {check}')
        start_sshd(t, device)
        t.equal(managed_ssh_check(lifecycle.doctor(device)[0]).get('status'), 'pass',
                f'managed_ssh after {SSHD} restarted')

    with t.step('pb doctor fails managed_ssh when PaperboatSshd is deleted; pb doctor --repair restores it', independent=True):
        t.cleanup(lambda: restore_sshd(t, device), f'restore {SSHD} after deletion')
        delete_sshd(t, device)
        check = managed_ssh_check(lifecycle.doctor(device)[0])
        t.equal(check.get('status'), 'fail', f'managed_ssh with {SSHD} deleted: {check}')
        t.check('missing' in check.get('summary', ''), f'managed_ssh summary: {check}')
        t.check('pb doctor --repair' in (check.get('recovery', '') + check.get('fix', '')), f'managed_ssh fix: {check}')
        repair_sshd(t, device)
        t.equal(managed_ssh_check(lifecycle.doctor(device)[0]).get('status'), 'pass',
                f'managed_ssh after pb doctor --repair')

    with t.step('Online in the account'):
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), device.machine_id, 'the listed machine is the one pb setup returned')

    with t.step('one pb per computer: a second user without administrator rights is refused', independent=True):
        one_pb.one_pb_per_computer(t, account, device)

    with t.step('a second user is refused by name while the Paperboat service runs', independent=True):
        if t.broken('operator-unnamed'):
            t.cleanup(lambda: device.sh("Start-Service -Name 'Paperboat'", timeout=300).ok(),
                      'restart the Paperboat service after the sabotage')
            device.sh("Stop-Service -Force -Name 'Paperboat'", timeout=300).ok()
            t.wait_until(lambda: device.service_manager_state().get('Paperboat', {}).get('state') != 'Running',
                         60, 'the Paperboat service stopped by the sabotage', interval=2)
        else:
            running = device.service_manager_state().get('Paperboat', {})
            t.check(running.get('state') == 'Running',
                    f'the named branch needs the Paperboat service running: {running}')
        operator = device.sh('$env:USERNAME', timeout=60).ok().stdout.strip()
        answers, _left, _made = one_pb.windows_second_user(t, device, [('status',)])
        _args, code, output = answers[0]
        why = named_refusal_problem(code, output, operator)
        t.check(not why, f'the second user\'s pb status {why} (exit {code}): {output[-600:]!r}')

    with t.step('pb daemon start starts the stopped daemon, and a second one changes nothing'):
        daemon_start.check(t, account, device, name)

    with t.step('signed out, the service starts its children by S4U logon and the machine is Online', independent=True):
        operator = device.sh('$env:USERNAME', timeout=60).ok().stdout.strip()
        ours = device.sh('[Diagnostics.Process]::GetCurrentProcess().SessionId', timeout=60).ok().stdout.strip()
        t.check(ours == '0', f'this harness runs in session {ours}, not session 0: logging {operator} off could drop it')
        before = device.host_state()['pid']
        session = qwinsta_session(device.sh('qwinsta', timeout=60).ok().stdout, operator)
        if session is None:
            t.log(f'{operator} has no session already; the S4U fallback is what a restart meets')
        else:
            done = device.sh(f'logoff {session}', timeout=120)
            t.equal(done.code, 0, f'logoff {operator} (session {session}): {done.output[-600:]}')
            t.wait_until(lambda: qwinsta_session(device.sh('qwinsta', timeout=60).ok().stdout, operator) is None,
                         90, f'no session for {operator} after logoff', interval=2)
        restarted = device.pb('service', 'restart', '--json', timeout=300)
        t.check(restarted.code == 0, f'pb service restart signed out exit {restarted.code}: '
                                     f'{(restarted.stdout + restarted.stderr)[-900:]}')
        state = lifecycle.host_up(t, device, 'host child running signed out (S4U logon)')
        t.check(state['pid'] != before, f'the host child is still pid {before} from before the sign-out')
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), device.machine_id, 'the machine that came back Online signed out')

    with t.step('pb uninstall in a restricted job is refused with the restricted-job message', independent=True):
        code, output = jobrun_uninstall(t, device, 'restricted')
        said = output.lower()
        t.check(code != 0, f'pb uninstall in a restricted job exited {code}: {output[-900:]}')
        t.check('restricted job' in said and 'administrator helper' in said,
                f'the refusal is not the restricted-job message: {output[-900:]!r}')
        t.check(device.exists(device.pb_path), 'pb is gone although the restricted-job uninstall was refused')

    with t.step('pb uninstall in a kill-on-close job: the elevated helper outlives the closed job and completes',
                independent=True):
        code, output = jobrun_uninstall(t, device, 'breakaway')
        t.check(code == 0, f'pb uninstall in a breakaway job exit {code}: {output[-900:]}')
        receipt = common.payload(common.document(output))
        status_path = str(receipt.get('completion_status_path') or '')
        t.check(status_path, f'the uninstall receipt names no completion status: {receipt}')
        # the launcher has already closed the job; a helper that did not break away would be dead now
        running = device.sh("if (Get-Process -Name 'paperboat-uninstall-helper' -ErrorAction SilentlyContinue) { 'running' }",
                            timeout=60).ok().stdout
        t.check('running' in running or helper_status(device, status_path) in ('scheduled', 'running'),
                f'the elevated helper is gone although its caller job only just closed; status={helper_status(device, status_path)}')
        t.wait_until(lambda: helper_status(device, status_path) == 'completed', HELPER_DONE,
                     'the elevated helper completes after outliving the job', interval=5)
        t.wait_until(lambda: not device.sh("if (Get-Process -Name 'paperboat-uninstall-helper' -ErrorAction SilentlyContinue) { exit 1 }",
                                           timeout=60).code,
                     120, 'the elevated helper process is gone', interval=3)
