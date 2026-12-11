"""G-27: doctor names a stopped daemon and its fix, bugreport uploads a redacted bundle, help is reachable."""
import io
import json
import re
import shlex
import zipfile

from e2e.core import config, platforms as P, verdict as V
from e2e.core.meta import golden
from e2e.fixtures import build, devices, product_checks
from e2e.suites.golden import common, lifecycle

REFERENCE = re.compile(r'support_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}')
SECRET_SHAPES = {
    'a Paperboat token': re.compile(rb'\b(?:pbat|pbet|pbrt|pbst|pbr)_[A-Za-z0-9_-]{20,}'),
    'a JWT': re.compile(rb'\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}'),
    'a private key': re.compile(rb'-----BEGIN [A-Z ]*PRIVATE KEY-----'),
    'a bearer credential': re.compile(rb'(?i)bearer\s+[A-Za-z0-9._~+/-]{20,}'),
}
STOPPED = re.compile(r'(?i)(service|daemon)[^.]*\b(not running|stopped|isn.t running)\b')
SSHD_SERVICE = 'PaperboatSshd'
# Win32_Service.StartMode as service_manager_state() reports it -> the sc.exe config start= value that restores it.
SC_START_MODES = {'Auto': 'auto', 'Manual': 'demand', 'Disabled': 'disabled'}
TRUSTED_CA_DIR = '/Library/Application Support/Paperboat/machineguard/trusted-ca'
SYSTEM_KEYCHAIN = '/Library/Keychains/System.keychain'


def sc_start_mode(start_mode):
    return SC_START_MODES[start_mode]


def approved_trust(verify_code, receipt):
    """The macOS approved-install end state (machineguard recordDarwinTrustOwnership): the OS itself verifies the
    root for ssl and pb's <pem>.installed receipt says installed."""
    return verify_code == 0 and receipt.strip() == 'installed'


@golden('G-27', title='doctor names cause and fix; bugreport uploads redacted; console status answers, docs and support linked',
        platforms=P.HOSTS,
        asserts=['with the daemon stopped pb doctor says the Paperboat service is not running and how to fix it',
                 'pb doctor --repair brings it back: doctor clean and exec works',
                 'pb bugreport --upload records a bundle on the server and prints its support_ id',
                 'the bundle is private to the user and holds no token, key, credential, address or command output',
                 'macOS: after an install whose certificate dialog nobody approved, pb status and pb doctor both say browser '
                 'HTTPS is not set up and name pb trust, and pb trust --help exists',
                 'GET /v1/support/<id> says recorded', 'the console\'s sidebar links Docs and Support to the configured docs URL and support address, and its status page link answers',
                 'Windows: pb doctor --repair restores a stopped and disabled PaperboatSshd (running again, doctor clean)',
                 'macOS: after the certificate is approved, pb trust succeeds, security verify-cert accepts the root '
                 'and its installed receipt exists'],
        timeout=1200, needs=['account', 'devices:2', 'browser'],
        breaks={'upload-blocked': 'the bug report cannot reach the server',
                'sshd-repair-skipped': 'pb doctor --repair is not run, so the disabled PaperboatSshd stays down',
                'trust-not-approved': 'nobody approves the certificate dialog, so pb trust stays pending'})
def run(t):
    account = t.account()
    peer = t.machine(account, 'peer', platform=P.LINUX)
    with t.setup('pb login on the peer'):
        common.sign_in(t, peer, account)
    machine = t.device('machine')
    name = t.unique('g27')
    with t.setup('install, pair and sign in the machine under test'):
        t.note('install', 'build')
        if machine.os == 'container':
            machine.hostname = name
        if machine.platform == P.MACOS:  # a Mac that trusts the root from an earlier cell shows no dialog to leave unapproved
            machine.sh(machine.UNTRUST, timeout=120).ok()
        machine.install_build(build.manifest()).ok()
        token = t.secret(account.enrollment_token())
        machine.pair(name, token).ok()
        devices.wait_online(t, account, name)
        machine.name = name
        common.sign_in(t, machine, account)
    marker = t.secret(f'g27out{t.tag}Zk9Qm2')
    env_marker = t.secret(f'g27env{t.tag}Vh4Lp7')
    with t.setup('traffic whose content must not reach a bug report'):
        reply = peer.pb('exec', name, '--timeout', '60s', '--env', f'E2E_PRIVATE={env_marker}', '--', *machine.echo(marker),
                        timeout=120)
        reply.ok()

    with t.step('daemon stopped: pb doctor names the cause and the fix', independent=True):
        machine.daemon_stop()
        report, result = lifecycle.doctor(machine)
        text = json.dumps(report)
        t.note('doctor_when_stopped', f'{report.get("overall")}: ' + '; '.join(lifecycle.failing(report))[:600])
        named = [c for c in report.get('checks', []) if c.get('status') != 'pass' and STOPPED.search(c.get('summary', ''))]
        t.check(named, f'no check says the Paperboat service is not running (overall {report.get("overall")}): {text[:1500]}')
        t.check(all(c.get('recovery') for c in named), f'the check names no fix: {named}')
        t.check(any('pb ' in c['recovery'] for c in named), f'the fix names no pb command: {named}')

    with t.step('pb doctor --repair', independent=True):
        if machine.os == 'container':
            machine.daemon_start()  # in a container the fix is to run the main command again
        else:
            machine.pb('doctor', '--repair', '--json', timeout=420)
        lifecycle.clean_doctor(t, machine, 'pb doctor after --repair') if machine.os != 'container' else None
        lifecycle.wait_online(t, account, name)
        lifecycle.host_up(t, machine, 'host child running after the repair')

        def works():
            answer = peer.pb('exec', name, '--timeout', '30s', '--', *machine.echo('repaired'), timeout=60)
            assert answer.code == 0 and 'repaired' in answer.stdout, answer.output[-600:]
            return True
        t.wait_until(works, 90, 'exec after the repair', interval=5)

    if machine.platform == P.WINDOWS:
        with t.step('Windows: pb doctor --repair restores a stopped and disabled PaperboatSshd', independent=True):
            before = machine.service_manager_state().get(SSHD_SERVICE, {})
            t.check(before.get('state') == 'Running', f'{SSHD_SERVICE} is not running before it is broken: {before}')

            def restore_sshd(before=before):
                machine.sh(f'sc.exe config {SSHD_SERVICE} start= {sc_start_mode(before["start"])}', timeout=60).ok()
                if before.get('state') == 'Running':
                    machine.sh(f'Start-Service -Name {SSHD_SERVICE}', timeout=120).ok()
            # registered before the break, so the service is put back as found on every exit path
            t.cleanup(restore_sshd, f'restore {SSHD_SERVICE} as found ({before})')
            machine.sh(f'sc.exe config {SSHD_SERVICE} start= disabled', timeout=60).ok()
            machine.sh(f'sc.exe stop {SSHD_SERVICE}', timeout=120).ok()

            def broken_sshd():
                now = machine.service_manager_state().get(SSHD_SERVICE, {})
                assert now.get('state') == 'Stopped' and now.get('start') == 'Disabled', now
                return True
            t.wait_until(broken_sshd, 60, f'{SSHD_SERVICE} stopped and disabled', interval=3)
            if not t.broken('sshd-repair-skipped'):
                machine.pb('doctor', '--repair', '--json', timeout=420)

            def repaired_sshd():
                now = machine.service_manager_state().get(SSHD_SERVICE, {})
                assert now.get('state') == 'Running', now
                return True
            t.wait_until(repaired_sshd, 90, f'{SSHD_SERVICE} running after pb doctor --repair', interval=3)
            lifecycle.clean_doctor(t, machine, 'pb doctor clean after the PaperboatSshd repair')

    extra = ['--server', 'https://127.0.0.1:9'] if t.broken('upload-blocked') else []
    with t.step('pb bugreport --upload'):
        result = machine.pb('bugreport', '--upload', '--json', *extra, timeout=300)
        bundle = common.payload(common.document(result.stdout or result.stderr))
        t.equal(result.code, 0, f'pb bugreport exit ({result.output[-1500:]})')
        t.equal(bundle.get('uploaded'), True, f'uploaded ({bundle.get("error")})')
        reference = bundle.get('correlation_id', '')
        t.check(REFERENCE.fullmatch(reference), f'no support_ id: {reference!r}')
        t.equal(bundle.get('server_correlation_id'), reference, 'the server recorded the same id')
        if reference not in t.support_refs:
            t.support_refs.append(reference)

    with t.step('the bundle is private and redacted', independent=True):
        path = bundle.get('bundle_path', '')
        t.check(path and machine.exists(path), f'no bundle at bundle_path {path!r}')
        private(t, machine, path)
        data = machine.read(path)
        forbidden = {'the enrollment token': token, 'command output': marker, 'a command environment value': env_marker,
                     'the account address': account.email}
        found = []
        with zipfile.ZipFile(io.BytesIO(data)) as archive:
            members = archive.namelist()
            t.check(members, 'the bundle is empty')
            for member in members:
                content = archive.read(member)
                found += [f'{what} in {member}' for what, value in forbidden.items()
                          if value and value.encode().lower() in content.lower()]
                found += [f'{what} in {member}' for what, pattern in SECRET_SHAPES.items() if pattern.search(content)]
        t.note('bundle_members', ' '.join(members)[:400])
        t.check(not found, f'the bundle holds secrets: {sorted(set(found))}')

    with t.step('the server knows the id', independent=True):
        def recorded():
            status, answer = account.api('GET', f'/support/{reference}')
            body = answer.get('data', answer) if isinstance(answer, dict) else {}
            assert status == 200 and body.get('status') == 'recorded', f'{status} {body}'
            return True
        t.wait_until(recorded, 60, 'GET /v1/support/<id> says recorded', interval=5)

    with t.step('docs and support linked in the console sidebar, status page answers'):
        links = t.browser(account, 'console').run(
            'console_help_links', args={'docsUrl': config.docs_url(), 'supportMailto': config.support_mailto()}, timeout=300)
        t.note('console_links', json.dumps(links.get('links', {})))

    # last: a Mac that already trusts the certificate ends the row with a SetupError (the unapproved case cannot be shown),
    # which must not skip the steps above
    if machine.platform == P.MACOS:
        with t.step('macOS: the unapproved certificate is named by pb status and pb doctor; pb trust exists', independent=True):
            report, _ = lifecycle.doctor(machine)
            state, problems = product_checks.trust_verdict(report, _text(machine.pb('status', timeout=120)))
            if state == 'trusted':
                raise V.SetupError('this Mac already trusts the certificate (neither pb status nor pb doctor warns), so '
                                   'nothing was left unapproved and the run proves nothing')
            helped = machine.pb('trust', '--help', timeout=60)
            problems += product_checks.trust_help_problems(helped.code, _text(helped))
            t.check(not problems, '; '.join(problems))

        with t.step('macOS: approving the certificate installs trust (verify-cert 0, installed receipt)', independent=True):
            pems = [line.strip() for line in
                    machine.sh(f'sudo -n ls {shlex.quote(TRUSTED_CA_DIR)}/*.pem', timeout=60).ok().stdout.splitlines()
                    if line.strip()]
            t.check(pems, f'no root in {TRUSTED_CA_DIR} for security verify-cert to judge')
            console_uid = machine.sh('stat -f %u /dev/console', timeout=60).ok().stdout.strip()
            t.check(console_uid.isdigit() and int(console_uid) > 0,
                    f'nobody is signed in at the console screen (uid {console_uid!r}), so pb trust cannot ask there')
            t.note('console_uid', console_uid)
            saved = machine.path(machine.workdir, 'trust-settings.admin.plist')
            machine.sh(f'sudo -n security authorizationdb read com.apple.trust-settings.admin > {shlex.quote(saved)}',
                       timeout=60).ok()

            def restore_right():
                if machine.exists(saved):
                    machine.sh(f'sudo -n security authorizationdb write com.apple.trust-settings.admin < {shlex.quote(saved)}',
                               timeout=60).ok()
                    machine.sh(f'rm -f {shlex.quote(saved)}', timeout=60).ok()
            # registered before the right is weakened, so it is restored as found on every exit path
            t.cleanup(restore_right, 'restore the trust-settings.admin rule as found')
            try:
                if not t.broken('trust-not-approved'):
                    # Stand in for the person at the screen, as tools/tls-inspect/rig.sh does on a pool Mac: the
                    # admin trust right becomes allow, so pb trust's own add-trusted-cert succeeds with no dialog
                    # nobody here could answer. The login-window case (console uid 0) cannot be reached over ssh.
                    machine.sh('sudo -n security authorizationdb write com.apple.trust-settings.admin allow', timeout=60).ok()
                trusted = machine.pb('trust', timeout=300)  # the unapproved dialog waits out guardTrustTimeout (2 min)
            finally:
                restore_right()
            t.equal(trusted.code, 0, f'pb trust exit ({trusted.output[-1200:]})')
            pems = [line.strip() for line in
                    machine.sh(f'sudo -n ls {shlex.quote(TRUSTED_CA_DIR)}/*.pem', timeout=60).ok().stdout.splitlines()
                    if line.strip()]  # listed again: pb trust may have rewritten the root under a new digest name
            approved = []
            for pem in pems:
                verify = machine.sh(f'/usr/bin/security verify-cert -p ssl -c {shlex.quote(pem)} -k {SYSTEM_KEYCHAIN}',
                                    timeout=60)
                receipt = machine.sh(f'sudo -n cat {shlex.quote(pem + ".installed")}', timeout=60)
                if approved_trust(verify.code, receipt.stdout if receipt.code == 0 else ''):
                    approved.append(pem)
            t.check(approved, f'no root in {TRUSTED_CA_DIR} both verifies for ssl in the System keychain and has '
                              'its installed receipt')


def _text(result):
    return (result.stdout or '') + (result.stderr or '')


def private(t, machine, path):
    if machine.is_windows:
        script = (f"(Get-Acl -LiteralPath '{path}').Access | ForEach-Object {{ $_.IdentityReference.Value }}")
        who = [line.strip() for line in machine.sh(script).ok().stdout.splitlines() if line.strip()]
        allowed = re.compile(r'(?i)(\\system|\\administrators|\\' + re.escape(machine.sh('$env:USERNAME').ok().stdout.strip()) + r')$')
        others = [entry for entry in who if not allowed.search(entry)]
        t.check(who and not others, f'the bundle is readable by others: {others}')
    else:
        flag = "-f %Lp" if machine.os == 'macos' else '-c %a'
        t.equal(machine.sh(f'stat {flag} "{path}"').ok().stdout.strip(), '600', 'mode of the bundle')
