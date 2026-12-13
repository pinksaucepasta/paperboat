"""G-04: install on Linux, set the computer up, and systemd runs a healthy daemon."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import build
from e2e.platforms.linux import manifest_version
from e2e.suites.golden import common, daemon_start, lifecycle


@golden('G-04', title='Linux: install, pb setup, systemd service active, doctor clean', platforms=(P.LINUX,),
        asserts=['pb install places pb and reports the build under test', 'pb setup --name adds this computer under that name',
                 'pb service status says running and systemd owns the daemon process (paperboatd.service)',
                 'the daemon is still running in later login sessions', 'pb doctor is healthy with every check passing',
                 'the account sees the machine Online under the name',
                 'pb daemon start brings a stopped daemon back Online with its host child running, and run again says it already runs and leaves the same host child process'],
        timeout=900, needs=['account', 'devices:1'],
        breaks={'service-stopped': 'the daemon service is stopped after setup'})
def run(t):
    account = t.account()
    device = t.device('machine')
    with t.setup('copy the build under test to the device (the published installer serves releases, not this build)'):
        # Nothing is prepared: that is the installer's own job.
        staged = device.stage_build(build.manifest())
        version = manifest_version(build.manifest())
        t.note('install', 'build')
        t.cleanup(lambda: device.sh(f'rm -f {staged}'), 'remove the copied build')
    name = t.unique('g04')

    with t.step('pb install'):
        # No terminal over ssh for pb's administrator prompt: run the elevated command, as LinuxDevice.uninstall does
        # (the pool user's passwordless sudo; the prompt itself is G-33's, at a real terminal).
        result = device.sh(f'sudo -n -- {staged} install --json', timeout=900)
        t.equal(result.code, 0, f'pb install exit ({result.output[-1500:]})')
        receipt = common.payload(common.document(result.stdout))
        executable = receipt.get('executable', '')
        t.check(executable.startswith('/') and device.exists(executable), f'no installed executable: {receipt}')
        t.equal(receipt.get('version'), version, 'installed version')
        lifecycle.expect_version(t, device, version)

    with t.step('pb login'):
        common.sign_in(t, device, account)

    with t.step('pb setup --name'):
        data = common.pb_json(t, device, 'setup', '--name', name, '--json', timeout=600)
        machine = data.get('machine') or {}
        t.equal(machine.get('alias'), name, 'machine name after pb setup')
        device.name, device.machine_id = name, machine.get('id', '')

    if t.broken('service-stopped'):
        device.daemon_stop()

    with t.step('service active and started by systemd'):
        lifecycle.service_running(t, device)
        state = device.service_manager_state()
        t.equal(state.get('ActiveState'), 'active', f'systemd ActiveState of paperboatd.service ({state})')
        t.check(state.get('FragmentPath', '').endswith('/paperboatd.service'), f'unit file: {state}')
        pid = state.get('MainPID', '0')
        t.check(pid.isdigit() and int(pid) > 0, f'systemd has no main process for paperboatd.service: {state}')
        owner = device.sh(f'cat /proc/{int(pid)}/cgroup; tr "\\0" " " < /proc/{int(pid)}/cmdline').ok().stdout
        t.check('paperboatd.service' in owner, f'pid {pid} is not in the cgroup of paperboatd.service: {owner[:300]}')

    with t.step('pb doctor clean', independent=True):
        lifecycle.clean_doctor(t, device)

    with t.step('Online in the account'):
        item = lifecycle.wait_online(t, account, name)
        t.equal(item.get('id'), device.machine_id, 'the listed machine is the one pb setup returned')

    with t.step('the daemon survives the end of the login sessions'):
        # every command above was its own ssh login; the same daemon process must still be there
        later = device.service_manager_state()
        t.equal(later.get('MainPID'), pid, f'daemon process after more logins ({later})')

    with t.step('pb daemon start starts the stopped daemon, and a second one changes nothing'):
        daemon_start.check(t, account, device, name)
