"""G-39: machines and teams, by wrapping the device-smoke scripts that already check them (tools/device-smoke).

Nothing of their logic is repeated here: each script runs unchanged, on the cell's own machine or on the controller, and what
it reports becomes one step.

  machines   machine_lifecycle.py rename|availability|capabilities|settings on the owner's machine (rename, keep-awake,
             capabilities), reset_lifecycle.py on the peer (`pb reset`, an interrupted pair keeps the old record, `pb pair`
             replaces it), machine_lifecycle.py revoke of the peer. On macOS only the keep-awake part runs (mac_keep_awake
             below): the same availability command on one paired Mac, with pmset itself checked; every other part of this
             row is Linux-only, and the macOS cell claims its four spare Linux hosts unused, as G-35 does (the host
             budget is per row).
  teams      team_commands.py and team_lifecycle.py --roles on a team the cell's owner buys (G-23's way): get/list/invite/
             cancel and the refusals, then invite/accept/decline, role, remove, leave and transfer ownership with a
             second throwaway account.
  business   team_business.py --parts business on a second team the cell's owner buys (its own, so copies never meet):
             roles, machine access in the personal log, audit log search and export, audit streaming to an HTTPS receiver
             and to an S3 store (versitygw in a container on the cell's own host). Runs beside the other parts.
  SSO team   on the smoke's SSO FIXTURE TEAM (E2E_SSO_TEAM, default paperboat-smoke-sso: the WorkOS organization with the
             fixture IdP's SAML connection and verified domain, the SSO and SCIM add-ons), under one cross-copy lock, the
             only steps copies take turns for: the cell's second account joins it, team_business.py --parts identity (SSO
             and SCIM status, setup links, Require SSO review/confirm, exempt, group-role map and its audit events), directory
              provisioning of a throwaway directory user (fixtures/identity.py, F19-05/06), SSO sign-in (JIT on) and
             Require SSO (sso_windows.py drives a Windows device, so its sequence runs on a Linux device:
             fixtures/identity.py), then the team is checked as found and the second account leaves it.
  two accounts  team_two_account.py (share/grant/approval/attach/transfer; its `suspension` section writes the server database,
             which a cell never has, so it is skipped) against the owner's machine and a fifth machine of the second account.
  one pb     F23-01 on the owner's machine: its operator account and root use pb, a second OS account without administrator
             rights is refused with who to ask, and gets no install, enrollment or machine record of its own.
  billing    billing_checks.py through fixture_checks.py: a team's seats, invoices, cancel, yearly plan, top-up, the
             sandbox purchase with its refund and a failed renewal. They make their own accounts and need the Stripe
             sandbox settings, so a run without them is SETUP-FAIL.

Grouped runner class: OWN. The row buys its own teams, signs in a second account, enrolls containers and changes the
smoke's SSO team (Require SSO), so it never shares a cell. Its copies run at the same time: only the SSO-team steps are
serialised (smoke_g39.team_lock), and the billing browsers run on the cell's browser runner, not on the controller."""
import os
from pathlib import Path

from e2e.core import config, platforms as P
from e2e.core.meta import golden
from e2e.fixtures import browser, devices, identity, one_pb, smoke_g39, smoke_g51, sso_idp, team_hosts_g39, teams
from e2e.suites.golden import common

PEER_CHECKS = ('rename', 'availability', 'capabilities', 'settings')
# the order of billing_checks.py's own steps; two chains run beside each other and beside the rest of the row
BILLING = (('billing-team-lifecycle', 'billing-team-yearly', 'billing-console'),
           ('billing-topup', 'billing-sandbox-purchase', 'billing-renewal-failure'))
BILLING_BOUND = 3000
BUSINESS_BOUND = 3000
# team_business.py prints PASS/FAIL lines in its own order; these are the parts of F19 they belong to
BUSINESS_GROUPS = (
    ('roles', ('another active member', 'pb team role sets')),
    ('identity', ('pb team sso', 'pb team scim', 'directory has a group')),
    ('access', ('find this machine', 'exec on the peer', 'reader token', 'the peer ', 'personal log')),
    ('search', ('filter by', 'free-text', 'event has actor', 'time range', 'cursor paging')),
    ('export', ('export',)),
    ('https', ('HTTPS', 'receiver with pb tunnel', 'events arrive', 'refused batch', 'retried and delivered')),
    ('s3', ('S3', 'gzip NDJSON')),
)
MAC_POLICY_BOUND = 180  # the availability service applies every HeartbeatInterval (at most 60 s, enforced on construction)
MAC_PMSET_BOUND = 180   # retries back off by at most 30 s between applies
PMSET_SECTIONS = ('Battery Power', 'AC Power', 'UPS Power')
GROUP_ASSERT = {'roles': 'F19-01 team roles: the owner changes a member to auditor, billing and back',
                'identity': 'F19-14 SSO and SCIM: status, setup links, Require SSO review/confirm, exempt, group-role map',
                'access': 'F19-07 machine access is in the personal audit log',
                'search': 'F19-07/08 audit log search by every filter, paging',
                'export': 'F19-09 audit log CSV and JSON export',
                'https': 'F19-10 audit stream to an HTTPS receiver: signed, retried',
                's3': 'F19-10 audit stream to an S3 store'}


def pmset_custom(text):
    """`pmset -g custom` -> {section: disablesleep or None when the section does not report it}, as readPMSet reads it
    (applier_darwin.go): macOS 26 hides the key in every section, which is the live fallback's case."""
    values, section = {}, ''
    for line in text.splitlines():
        trimmed = line.strip()
        if trimmed.endswith(':'):
            candidate = trimmed[:-1]
            section = candidate if candidate in PMSET_SECTIONS else ''
            if section:
                values.setdefault(section, None)
            continue
        fields = trimmed.split()
        if section and len(fields) == 2 and fields[0] == 'disablesleep':
            value = int(fields[1])
            if value not in (0, 1):
                raise ValueError(f'pmset disablesleep {value} in {section}')
            values[section] = value
    return values


def pmset_live(text):
    """`pmset -g` -> the live SleepDisabled value, as readPMSetLive parses it; None when the line is not there."""
    for line in text.splitlines():
        fields = line.strip().split()
        if len(fields) == 2 and fields[0] == 'SleepDisabled':
            value = int(fields[1])
            if value not in (0, 1):
                raise ValueError(f'pmset SleepDisabled {value}')
            return value
    return None


def pmset_keep_awake_agrees(live, custom):
    """The OS agrees with keep-awake the way the product verifies it: live SleepDisabled 1, and every source pmset
    reports at 1 (a source that hides the key defers to the live value)."""
    return live == 1 and bool(custom) and all(value in (1, None) for value in custom.values())


def mac_pmset(machine):
    """(live SleepDisabled, {section: disablesleep or None}) of the Mac right now."""
    return (pmset_live(machine.sh('/usr/bin/pmset -g', timeout=60).ok().stdout),
            pmset_custom(machine.sh('/usr/bin/pmset -g custom', timeout=60).ok().stdout))


def mac_availability(machine, machine_id):
    """The machine's availability policy as the server reports it; {} when it cannot be read (a wait probe)."""
    try:
        result = machine.pb('--workspace', 'personal', 'machine', 'list', '--all', '--json', timeout=90)
        if result.code != 0:
            return {}
        catalog = common.payload(common.document(result.stdout))
        return next((item.get('availability') or {} for item in catalog.get('machines') or []
                     if item.get('id') == machine_id), {})
    except Exception:  # noqa: BLE001 a probe answering garbage is "not applied yet", never a crash of the wait
        return {}


def mac_set_availability(t, machine, machine_id, mode):
    """`pb machine availability <id> --mode ...` on the Mac itself; its receipt's availability (desired_version)."""
    result = machine.pb('machine', 'availability', machine_id, '--mode', mode.replace('_', '-'), '--json', timeout=90)
    t.check(result.code == 0, f'pb machine availability {mode} exit {result.code}: {(result.stdout + result.stderr)[-600:]}')
    availability = common.payload(common.document(result.stdout)).get('availability') or {}
    t.check(availability.get('desired_version') is not None,
            f'pb machine availability {mode} printed no desired version: {availability}')
    return availability


def mac_wait_availability(t, machine, machine_id, version, mode):
    """Wait until the server reports this version of the policy applied on the Mac, as machine_lifecycle.py waits."""
    def applied():
        policy = mac_availability(machine, machine_id)
        return policy if policy.get('status') == 'applied' and policy.get('observed_version') == version \
            and policy.get('observed_mode') == mode else False
    return t.wait_until(applied, MAC_POLICY_BOUND, f'availability {mode} applied on the Mac', interval=5)


def restore_mac_availability(t, machine, machine_id, mode, found_pmset):
    """Cleanup: the mode and the pmset values as found, through the same pb command that changed them."""
    if mac_availability(machine, machine_id).get('desired_mode') != mode:
        mac_wait_availability(t, machine, machine_id,
                              mac_set_availability(t, machine, machine_id, mode)['desired_version'], mode)
    t.wait_until(lambda: mac_pmset(machine) == found_pmset, MAC_PMSET_BOUND, 'pmset back to as found', interval=5)


def mac_keep_awake(t):
    """The macOS cell of G-39: only keep-awake, on one paired Mac. `pb machine availability` must make pmset itself
    agree (the applier sets `pmset -a disablesleep 1` and verifies it against `pmset -g custom`, falling back to the
    live SleepDisabled on macOS 26), and allow-sleep must put the pmset values found back. The four spare Linux hosts
    are claimed unused before the Mac (devices:5 is per row, and a Mac is claimed last), as G-35 claims its spares."""
    owner = t.account('owner')
    for spare in ('spare1', 'spare2', 'spare3', 'spare4'):
        t.device(spare, platform=P.LINUX)
    machine = t.machine(owner, 'machine')
    with t.setup('pb login on the Mac'):
        common.sign_in(t, machine, owner)
    with t.setup('the availability mode and the pmset values as found'):
        found_mode = mac_availability(machine, machine.machine_id).get('desired_mode') or 'allow_sleep'
        found_pmset = mac_pmset(machine)
    t.cleanup(lambda: restore_mac_availability(t, machine, machine.machine_id, found_mode, found_pmset),
              'the Mac availability mode and its pmset values as found')
    with t.step('macOS keep-awake: pb machine availability makes pmset show sleep disabled', independent=True):
        if t.broken('mac-keep-awake-not-set'):  # allow-sleep instead: the OS is never told to stay awake
            mac_wait_availability(t, machine, machine.machine_id,
                                  mac_set_availability(t, machine, machine.machine_id, 'allow_sleep')['desired_version'],
                                  'allow_sleep')
        else:
            mac_wait_availability(t, machine, machine.machine_id,
                                  mac_set_availability(t, machine, machine.machine_id, 'keep_awake')['desired_version'],
                                  'keep_awake')
        t.wait_until(lambda: pmset_keep_awake_agrees(*mac_pmset(machine)), MAC_PMSET_BOUND,
                     'pmset to show sleep disabled after keep-awake', interval=5)
        live, custom = mac_pmset(machine)
        t.check(live == 1, f'pmset -g SleepDisabled is {live!r}, wanted 1')
        reported = {section: value for section, value in custom.items() if value is not None}
        t.check(all(value == 1 for value in reported.values()),
                f'pmset -g custom disablesleep is {reported}, wanted 1 where reported')
        t.note('pmset_custom_disablesleep', 'reported' if reported else 'hidden: the live SleepDisabled is the check')
    with t.step('macOS allow-sleep: pmset is back to the values found', independent=True):
        if not t.broken('mac-keep-awake-not-set'):
            mac_wait_availability(t, machine, machine.machine_id,
                                  mac_set_availability(t, machine, machine.machine_id, 'allow_sleep')['desired_version'],
                                  'allow_sleep')
        t.wait_until(lambda: mac_pmset(machine) == found_pmset, MAC_PMSET_BOUND,
                     'pmset back to as found after allow-sleep', interval=5)


def group_lines(lines):
    """{group: [(verdict, text)]} of team_business.py's PASS/FAIL lines; a line no group names keeps the part before it."""
    found, current = {name: [] for name, _ in BUSINESS_GROUPS}, BUSINESS_GROUPS[0][0]
    for verdict, text in lines:
        for name, words in BUSINESS_GROUPS:
            if any(word in text for word in words):
                current = name
                break
        found[current].append((verdict, text))
    return found


def business_arguments(team, api, pb, biz, peer, command, peer_command, store):
    """team_business.py's command line for the business parts (the cell's own team), as fixture_checks.team_business gives it."""
    arguments = ['--team', team, '--parts', 'business', '--cmd', command, '--api', api, '--pb', pb, '--alias', biz.name,
                 '--peer-alias', peer.name, '--peer-cmd', peer_command,
                 '--s3-origin', f'127.0.0.1:{smoke_g39.S3_PORT}', '--s3-region', 'eu-central-1']
    return [*arguments, '--s3-list-cmd', store] if store else arguments


def identity_arguments(team, api, pb, command, member_id):
    """team_business.py's command line for the SSO and SCIM parts, on the SSO team through the owner's profile."""
    return ['--team', team, '--parts', 'identity', '--identity-commands', '--cmd', command, '--api', api, '--pb', pb,
            '--member', member_id]


def run_business(t, biz, peer, team, store_down):
    """team_business.py on the controller against the cell owner's two machines. Runs beside the main body: no assertions."""
    store = '' if store_down else smoke_g39.start_s3(t, biz, t.unique('g39s3'))
    api = common.pb_json(t, biz, 'config', 'show', '--json')['server_url']
    if store_down:  # the audit stream is pointed at a store nothing runs
        store = f'{smoke_g39.ssh_prefix(biz)} true'
    arguments = business_arguments(team, api, biz.pb_path, biz, peer, smoke_g39.ssh_prefix(biz),
                                   smoke_g39.ssh_prefix(peer), store)
    return smoke_g39.controller(t, 'team_business.py', *arguments, limit=BUSINESS_BOUND)


def remote_browser_env(t):
    """The billing checks' browsers run on the cell's browser runner (tools/device-smoke/remote_chrome.sh): node and the
    sessions stay on the controller, Chromium does not (last night's controller ran ~40 of them at load 22)."""
    host = browser.host_for(t)
    return {'SMOKE_PW_CHROMIUM': str(Path(config.DEVICE_SMOKE) / 'remote_chrome.sh'),
            'SMOKE_BROWSER_HOST': host.alias, 'SMOKE_BROWSER_BIN': browser.chromium_on(host)}


def run_billing(t, names, env):
    """Each billing check as fixture_checks.py runs it; one result per name. Their machines run the build under test,
    not whatever binary the controller's smoke settings still name."""
    manifest = os.environ.get('E2E_BUILD')
    if manifest:
        env = {**env, 'SMOKE_FIXTURE_PB': str(Path(manifest).parent / 'pb-linux-amd64')}
    return {name: smoke_g39.controller(t, 'fixture_checks.py', name, limit=BILLING_BOUND, env=env) for name in names}


class SsoTeamRestore:
    """Everything a copy changes on the shared SSO team, put back under the team's lock: the second account's exemption
    and membership, Require SSO off, JIT as it was found. Run at the end of the locked steps and again (it is idempotent)
    as a cleanup, so a copy that died part-way never leaves the team changed for the others, nor changes it while
    another copy holds the lock."""

    def __init__(self, t, team):
        self.t, self.team, self.admin, self.leave, self.member_id, self.jit, self.token = t, team, None, None, '', None, ''

    def __call__(self):
        if self.admin is None:
            return
        admin, team = self.admin, self.team
        with smoke_g39.team_lock(self.t, team):
            if self.member_id:
                admin.run('team', 'sso', 'exempt', team, self.member_id, '--remove', timeout=90)
            admin.run('team', 'sso', 'enforce', team, 'off', timeout=90)
            if self.leave:
                self.leave()
            if self.jit is not None and self.token:
                smoke_g39.set_jit(self.t, self.token, team, self.jit)


@golden('G-39', title='Machines and teams: reset/rename/revoke/keep-awake, team roles, SSO/SCIM, audit streaming, team billing',
        platforms=(P.LINUX, P.MACOS),
        asserts=['machine rename, availability (keep-awake), capabilities and settings change the machine and are restored',
                 'macOS: `pb machine availability --mode keep-awake` on the Mac makes pmset agree (live SleepDisabled 1, and '
                 'disablesleep 1 in `pmset -g custom` on every section that reports it); `--mode allow-sleep` restores the '
                 'pmset values found',
                 '`pb reset` then `pb pair` replaces the machine record with the same name and local address; an interrupted '
                 'pair keeps the old one; a revoked machine is gone and refused',
                 'the team commands list, show, invite, cancel and refuse what one account alone cannot do; with a second '
                 'account roles, remove, leave and transfer ownership work and leave the team as it was',
                 'with two accounts a machine is shared, granted, approved and attached to a team, transferred to the team and '
                 'removed',
                 'one pb per computer (F23-01): the operator account and root use it; a second OS user without administrator '
                 'rights is refused with who to ask, with no second install, enrollment or machine record, no hang or crash',
                 'SSO sign-in works for the SSO user, and Require SSO refuses a non-SSO member until exempt or switched off',
                 'SCIM status, setup and group-role mapping (one directory.group_role_changed audit event per changed mapping, none '
                 'when unchanged, owner refused with 400); audit log search and export; the audit stream reaches an HTTPS '
                 'receiver and an S3 store',
                 'F19-05/06 directory provisioning: a throwaway directory user in finance (mapped to billing) is held as an '
                 'invitation with that role within the sync bound (90 s: the 5 s WorkOS event poll plus event delivery and one '
                 'reconcile, one directory.member_invited event); leaving the group drops the mapped role, suspending the user '
                 'cancels it, the owner stays a member, and the map and directory are restored',
                 "a team's seats, invoices, cancel, yearly plan, top-up, purchase refund and failed renewal behave as billing_checks.py asserts",
                 'no smoke fixture is left changed: Require SSO off, nobody exempt'],
        timeout=3600, needs=['account:2', 'team', 'devices:5'],
        breaks={'foreign-team': 'team_commands.py is pointed at the smoke team, which the cell\'s owner does not own',
                'sso-not-enforced': 'Require SSO is never turned on before the member is expected to be refused',
                'store-down': 'the audit stream is pointed at an S3 store nothing runs',
                'directory-map-cleared': 'the finance group-role map is cleared before the throwaway directory user joins '
                                         'finance, so it is not held with role billing',
                'mac-keep-awake-not-set': 'macOS only: allow-sleep is set instead of keep-awake, so pmset never shows '
                                          'sleep disabled'})
def run(t):
    if t.platform == P.MACOS:  # the macOS cell runs only the keep-awake leg; everything below is Linux-only
        mac_keep_awake(t)
        return
    owner = t.account('owner')
    member = t.account('member')
    machine = t.machine(owner, 'machine')
    peer = t.machine(owner, 'peer')
    member_machine = t.machine(member, 'member-machine')
    biz = t.device('biz')  # the business parts' machines: all hosts are claimed before any fixture is read
    biz_peer = t.device('biz-peer')
    foreign, store_down, not_enforced = t.broken('foreign-team'), t.broken('store-down'), t.broken('sso-not-enforced')
    map_cleared = t.broken('directory-map-cleared')
    sso_state = sso_idp.ensure_sso_state(t)  # its IdP runner claim comes before the paid team, so a failed claim buys nothing

    with t.setup('the Stripe sandbox settings (SETUP-FAIL before anything is bought)'):
        smoke_g39.require_stripe_sandbox()
        if not store_down:
            smoke_g39.require_s3_keys()
    with t.setup('pb login on the owner\'s machines'):
        common.sign_in(t, machine, owner)
        common.sign_in(t, peer, owner)
        common.sign_in(t, member_machine, member)
    with t.setup('a paid team with the second account in it'):
        team = teams.create_with_member(t, owner, member, seats=3)  # team_commands.py invites a third address
    with t.setup('a second paid team for the business checks (roles, audit log, streams): its own, never shared'):
        business_team = teams.create_with_member(t, owner, member)
    with t.setup('the smoke fixtures: SSO team, operator and SSO user sessions, Stripe sandbox'):
        smoke_team, sso_team = smoke_g39.smoke_team(), smoke_g39.sso_team()
        operator = smoke_g39.fixture_account(t, 'operator', smoke_g39.operator_state())
        sso_user = smoke_g39.fixture_account(t, 'sso-user', sso_state)
        for device, role in ((biz, 'biz'), (biz_peer, 'peer')):
            devices.provision(t, device, owner, t.unique(role))
            common.sign_in(t, device, owner)
        billing_dir = t.dir / 'billing'  # the checks keep each throwaway login under TMPDIR: a killed one is deleted below
        (billing_dir / 'tmp').mkdir(parents=True, exist_ok=True)
        billing_env = {**smoke_g39.stripe_env(), **remote_browser_env(t), 'TMPDIR': str(billing_dir / 'tmp'),
                       'SMOKE_RESULTS_DIR': str(billing_dir)}
        t.cleanup(lambda: smoke_g51.delete_accounts(billing_dir, env=billing_env),
                  "delete this cell's throwaway billing accounts a killed check left")

    business = smoke_g39.Background(lambda: run_business(t, biz, biz_peer, business_team.id, store_down))
    billing = [smoke_g39.Background(lambda names=names: run_billing(t, names, billing_env)) for names in BILLING]

    for name in PEER_CHECKS:
        with t.step(f'machine {name}', independent=True):
            done = smoke_g39.run(t, machine, 'machine_lifecycle.py', name, limit=900)
            smoke_g39.expect(t, done, f'machine_lifecycle.py {name}', check=f'machine-{name}')

    with t.step('team commands: get, list, invite, cancel, and the refusals of one account alone', independent=True):
        done = smoke_g39.run(t, machine, 'team_commands.py', '--team', smoke_team if foreign else team.id,
                             '--mail-domain', config.mail_domain(), limit=900)
        smoke_g39.expect(t, done, 'team_commands.py', check='team-commands')

    profile = []

    def teammate_profile():
        """The second account's profile on the owner's machine (teammate_login.py with its 1-day token), made once."""
        if not profile:
            token = smoke_g39.mint_token(t, member, t.unique('g39mate'))
            # the empty parent is the harness's too: left behind, uninstall reports it and the cleanup check fails
            t.cleanup(lambda: machine.sh('d="$HOME/.local/state/paperboat/device-smoke"; rm -rf "$d/teammate"; '
                                         'rmdir "$d" 2>/dev/null || true', timeout=60),
                      'the teammate profile of the second account')
            login = smoke_g39.run(t, machine, 'teammate_login.py', team.id, input=token + '\n', limit=300)
            t.check(login.code == 0, f'teammate_login.py exit {login.code}: {login.detail()}')
            profile.append(True)

    with t.step('team roles, remove, leave and transfer ownership with a second account', independent=True):
        teammate_profile()
        done = smoke_g39.run(t, machine, 'team_lifecycle.py', '--roles', '--team', team.id, limit=1500)
        smoke_g39.expect(t, done, 'team_lifecycle.py --roles', check='team-roles')

    report = None
    with t.step('team_business.py ran on the business team', independent=True):
        report = business.result()
        t.check(report.lines(), f'team_business.py printed no PASS/FAIL line: {report.detail()}')

    # the SSO team: the only steps the copies take turns for. biz-peer is free now (the business parts are done).
    owner_token = smoke_g39.mint_token(t, operator, t.unique('g39sso'))
    identity_report = None
    restore = SsoTeamRestore(t, sso_team)
    restore.token = owner_token
    t.cleanup(restore, f'the SSO team {sso_team} as found: Require SSO off, nobody exempt, JIT as found, member out')
    with smoke_g39.team_lock(t, sso_team):
        admin = None
        with t.step(f'the SSO team is ready: JIT on, the second account joins {sso_team}', independent=True):
            admin = identity.admin_profile(t, biz_peer, owner_token)
            restore.admin = admin
            restore.jit = bool(((admin.json('team', 'sso', 'status', sso_team, timeout=90) or {}).get('sso') or {}).get('jit'))
            t.check(smoke_g39.set_jit(t, owner_token, sso_team), f'JIT provisioning is not on for {sso_team}')
            restore.member_id = member.account_id
            restore.leave = identity.join_team(t, admin, sso_team, member, member_machine, cleanup=False)
        with t.step('team_business.py --parts identity ran on the SSO team', independent=True):
            t.check(admin, 'no owner profile on the SSO team')
            api = common.pb_json(t, biz_peer, 'config', 'show', '--json')['server_url']
            identity_report = smoke_g39.controller(t, 'team_business.py', *identity_arguments(
                sso_team, api, admin.wrapper(), smoke_g39.ssh_prefix(biz_peer), member.account_id), limit=900)
            t.check(identity_report.lines(), f'team_business.py printed no PASS/FAIL line: {identity_report.detail()}')
        with t.step('the directory group-role map is audited: one event per change, none when unchanged, owner refused',
                    independent=True):
            t.check(admin, 'no owner profile on the SSO team')
            identity.directory_group_audit(t, admin, owner_token, sso_team)
        with t.step('directory provisioning: a finance directory user is held with the mapped billing role, '
                    'loses it outside the group and is cancelled when suspended', independent=True):
            t.check(admin, 'no owner profile on the SSO team')
            identity.directory_provisioning(t, admin, sso_team, clear_map=map_cleared)
        with t.step('SSO sign-in: the SSO user signs in and reads the team', independent=True):
            identity.sso_login(t, biz_peer, sso_user, sso_team)
        with t.step('Require SSO refuses a non-SSO member until exempt or switched off', independent=True):
            t.check(admin, 'no owner profile on the SSO team')
            identity.require_sso(t, biz_peer, member, owner_token, sso_team, skip_enforce=not_enforced, owner=admin,
                                 restore_cleanup=False)
    with t.step('the SSO team is as it was found: Require SSO off, nobody exempt, JIT as found', independent=True):
        restore()  # takes the lock again
        t.check(admin, 'no owner profile on the SSO team')
        status = admin.json('team', 'sso', 'status', sso_team, timeout=90)
        t.equal((status.get('sso') or {}).get('required'), False, 'Require SSO on the SSO team')
        t.check(not (status.get('sso') or {}).get('exempt'), f'members are still exempt: {status.get("sso")}')
        t.equal(bool((status.get('sso') or {}).get('jit')), restore.jit, 'JIT on the SSO team')
        team_now = admin.json('team', 'get', sso_team, timeout=90)
        t.check(not any(m.get('account_id') == member.account_id and m.get('active') for m in team_now.get('members', [])),
                f'the second account is still a member of {sso_team}')

    lines = (identity_report.lines() if identity_report else []) + (report.lines() if report else [])
    parts = group_lines(lines)
    for name, assertion in GROUP_ASSERT.items():
        with t.step(assertion, independent=True):
            found = parts.get(name) or []
            source = identity_report if name == 'identity' else report
            t.check(found, f'team_business.py checked nothing of {name}: {source.detail() if source else "it did not run"}')
            bad = [text for verdict, text in found if verdict == 'FAIL']
            t.check(not bad, f'{name}: ' + '; '.join(bad[:4]))

    for number, chain in enumerate(billing, 1):
        finished = {}
        with t.step(f'team billing chain {number} ran', independent=True):  # a crash here must not skip the steps after it
            finished = chain.result()
        for name, done in finished.items():
            with t.step(f'team billing: {name}', independent=True):
                smoke_g39.expect(t, done, name, check=name)

    # destructive steps last: the second account's machine joins the team and is removed, then the peer is reset and
    # re-paired, then revoked
    with t.step('team machines with two accounts: share, grant, approval, resources, transfer to the team and back',
                independent=True):
        done = smoke_g39.controller(t, 'team_two_account.py', *team_hosts_g39.two_account_arguments(
            team.id, machine, machine.machine_id, team_hosts_g39.member_prefix(member_machine),
            member_machine.machine_id, member_machine.pb_path), limit=1800)
        rows = team_hosts_g39.results(done.output)
        t.check(rows, f'team_two_account.py printed no result row: exit {done.code} {done.detail()}')
        bad = [f'{name}: {detail}' for verdict, name, detail in rows if verdict != 'PASS']
        t.check(done.code == 0 and not bad, f'team_two_account.py exit {done.code}: ' + '; '.join(bad[:4]))

    with t.step('one pb per computer: the operator and root use it, a second user without administrator rights is refused',
                independent=True):
        one_pb.one_pb_per_computer(t, owner, machine)

    peer_record = []  # `pb reset` removes the registration file: read it first, for the revoke if the pair then fails

    with t.step('pb reset then pb pair replaces the machine record; a failed pair keeps the old one', independent=True):
        peer_record.append(smoke_g39.registration(peer))
        first = smoke_g39.run(t, peer, 'reset_lifecycle.py', 'reset', input='\n', limit=900)
        t.check(first.code == 0, f'reset_lifecycle.py reset exit {first.code}: {first.detail()}')
        phase = next((item for item in first.receipts if item.get('phase') == 'reset'), None)
        t.check(phase and phase.get('assigned_ip'), f'the reset phase printed no old record: {first.detail()}')
        listed = common.pb_json(t, machine, '--workspace', 'personal', 'machine', 'list', '--all', '--json', timeout=120)
        old = [item for item in listed.get('machines', []) if item.get('id') == phase['old_machine_id']]
        t.check(old and old[0].get('alias') == phase['alias'] and old[0].get('assigned_ip') == phase['assigned_ip'],
                'a failed pair after reset lost the old record, its name or its local address')
        second = smoke_g39.run(t, peer, 'reset_lifecycle.py', 'pair', input='\n', limit=900)
        item = smoke_g39.expect(t, second, 'reset_lifecycle.py pair', check='reset-lifecycle')
        for flag in ('old_record_removed', 'local_address_kept', 'new_record_same_alias', 'inbox_preserved'):
            t.check(item.get(flag) is True, f'reset + pair: {flag} is {item.get(flag)}')

    with t.step('machine revoke: the revoked machine is gone from the account and refused', independent=True):
        target = smoke_g39.latest_registration(t, peer, peer_record)
        account_id = smoke_g39.registration(machine)['account_id']
        done = smoke_g39.run(t, machine, 'machine_lifecycle.py', 'revoke', '--machine-id', target['machine_id'],
                              '--expected-account', account_id, limit=600)
        smoke_g39.expect(t, done, 'machine_lifecycle.py revoke', check='machine-revoke')
