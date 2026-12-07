"""G-06: install on Windows, set the computer up, services run without any console window."""
import os
import subprocess
import sys

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, one_pb
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common, daemon_start, lifecycle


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


@golden('G-06', title='Windows: install, pb setup, services running, no console window', platforms=(P.WINDOWS,),
        asserts=['pb install without administrator rights is refused, naming administrator and pb install, and installs nothing',
                 'pb install places pb and reports the build under test', 'pb setup --name adds this computer',
                 'the Paperboat services are running and start automatically; pb service status says running',
                 'pb setup prepared OpenSSH: the recorded SSH port is listening',
                 'restarting the service from the signed-in desktop opens no console window (F1-13)',
                 'pb doctor is clean and the account sees the machine Online',
                 'one pb per computer (F23-01): the operator uses it elevated; a second OS user without administrator rights '
                 'is refused with who to ask, with no second install, enrollment or machine record, no hang or crash',
                 'pb daemon start brings a stopped daemon back Online with hostd running, and run again says it already runs and leaves the same hostd process'],
        timeout=2100, needs=['account', 'devices:1'],
        breaks={'service-stopped': 'the daemon service is stopped after setup'})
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

    with t.step('services running'):
        lifecycle.service_running(t, device)
        services = device.service_manager_state()
        daemons = {k: v for k, v in services.items() if k.startswith('PaperboatLocalDaemon')}
        t.check(daemons, f'no PaperboatLocalDaemon service: {sorted(services)}')
        stopped = {k: v['state'] for k, v in services.items() if v['state'] != 'Running' and v['start'] == 'Auto'}
        t.check(not stopped, f'automatic Paperboat services that are not running: {stopped}')
        t.check(all(v['start'] == 'Auto' for v in daemons.values()), f'the daemon does not start automatically: {daemons}')

    with t.step('pb doctor clean', independent=True):
        lifecycle.clean_doctor(t, device)

    with t.step('Online in the account'):
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), device.machine_id, 'the listed machine is the one pb setup returned')

    with t.step('one pb per computer: a second user without administrator rights is refused', independent=True):
        one_pb.one_pb_per_computer(t, account, device)

    with t.step('pb daemon start starts the stopped daemon, and a second one changes nothing'):
        daemon_start.check(t, account, device, name)
