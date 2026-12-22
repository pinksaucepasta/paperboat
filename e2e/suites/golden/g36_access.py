"""G-36: access. Private local access, the workspace policy file with a deny rule that blocks, machine tags and scoped API tokens.

The row runs the existing device-smoke checks (tools/device-smoke) unchanged against the cell's own throwaway accounts and
machines, one golden step per smoke check (fixtures/smoke_g36.py reads their PASS/FAIL lines and receipts):
  local_access.py          F9-01/F9-02: https://<port>.<machine>.<local domain>, https://<machine>.<local domain>:<port>,
                           raw TCP on the machine's 127.100.x address and `pb access machine --port --listen`
  pac_check (own step)     the OS auto-proxy pb's hostd sets for private names: present while pb runs, prior restored
                           when it stops (macOS networksetup; Windows HKCU and headless Linux must stay untouched)
  tunnel_private_access*   C126: `pb access tunnel` by route and by tunnel id on a private tcp_private route
  policy_cli.py            C244-C253: pb policy get/set/test/explain/versions/restore/schema, pb api-token create/list/revoke
  machine_tags.py          C262, F18-11: pb machine tag add/remove/set, machine list --tag, policy file, pb status
  policy_token.py          F18-06: a token scoped to exec on one machine, and to a tag, and its end
  policy_team.py           F18-02/04/05/07/08: a team member is refused with no rule, allowed by a grant, refused again by a deny
                           rule (which a personal deny turns off for the owner too), and the rule is named by explain
then, once the smoke restored the team policy, the member is allowed again by a grant and runs a command.
The controller is the platform under test (Linux, macOS or Windows); the others are Linux peers.

LAST: `teams.create_with_member` buys a paid team in the Stripe sandbox, so this row needs its own team and runs after the shared-setup
rows of its cell; the token holder ends signed out and the team's machine share is removed (cleanups restore the rest)."""
import shlex

from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smoke_g36 as S
from e2e.suites.golden import common, g17_tunnel

LOCAL = [('private-address', 'raw TCP on the private 127.100.x address'),
         ('explicit-listen', 'pb access machine --port --listen forwards raw TCP'),
         ('https-port-host', 'https://<port>.<machine>.<local domain> opens with trusted HTTPS'),
         ('https-host-port', 'https://<machine>.<local domain>:<port> opens with trusted HTTPS')]
POLICY = [('C250-schema', 'pb policy schema'), ('C244-get', 'pb policy get'), ('C248-versions', 'pb policy versions'),
          ('C246-test', 'pb policy test passes a good file'), ('C246-test-invalid', 'pb policy test names the bad rule'),
          ('C245-set', 'pb policy set saves'), ('C244-get-file-with-comments', 'pb policy get keeps the file with its comments'),
          ('C247-explain-owner', 'pb policy explain names the owner guardrail'), ('C249-restore', 'pb policy restore'),
          ('C248-versions-kinds', 'the restore is a new version after the save'), ('C251-create', 'pb api-token create'),
          ('C252-list', 'pb api-token list never shows the secret'), ('C253-revoke', 'pb api-token revoke')]
TAGS = [('C262 add two tags', 'pb machine tag add (prefix optional)'), ('C262 remove one tag', 'pb machine tag remove'),
        ('C262 set the full list', 'pb machine tag set'), ('C262 pb machine tag <machine> shows', 'pb machine tag shows the tags'),
        ('C262 an invalid tag is refused', 'an invalid tag is refused'),
        ('F18-11 pb machine list --tag', 'pb machine list --tag lists only the tagged machine'),
        ('F18-11 the tags live in the policy file', 'the tags are in the policy file'),
        ('F18-11 pb status shows', 'pb status shows the machine tags'), ('clear the tags again', 'the tags are cleared')]
TOKEN = [('create a token scoped to exec on', 'pb api-token create --scope'), ('pb login --api-token', 'pb login --api-token -'),
         ('exec on the scoped machine works', 'exec on the scoped machine works'),
         ('exec on another machine is outside the scope', 'exec on another machine is outside the scope'),
         ('a write outside the scope is refused', 'a write outside the scope is refused'),
         ('revoke the token', 'pb api-token revoke'), ('revoking ends the token session', 'revoking ends the token session'),
         ('tag the scoped machine tag:ci', 'a machine is tagged tag:ci in the policy'),
         ('create a token that may only exec on tag:ci', 'a token scoped to a tag'),
         ('sign in with the tag:ci token', 'sign in with the tag token'),
         ('exec on the tag:ci machine works', 'exec on the tagged machine works'),
         ('the use is attributed to the token', 'the use is attributed to the token'),
         ('restore the personal policy', 'the policy is restored'),
         ('without the tag the token finds no such machine', 'without the tag the token finds no such machine'),
         ('revoke the tag:ci token', 'the tag token is revoked')]
DENY = [('owner reads the team policy', 'the owner reads the team policy'),
        ('share the owner machine into the team', 'the machine is shared into the team'),
        ('no rule: the member is refused', 'no rule: the member is refused'),
        ('simple view: grant exec to every member', 'a grant gives every member exec'),
        ('the member can exec', 'the member runs a command through the grant'),
        ('F18-05 the review lists the member losing exec', 'the review before the save lists the member losing exec'),
        ('F18-04 a failing in-file test blocks the save', 'a failing in-file test blocks the save'),
        ('F18-04 who-can lists the member while the grant allows it', 'who-can lists the member before the deny'),
        ('a deny rule is saved after the access review', 'a deny rule is saved'),
        ('deny wins over the grant: the member is refused', 'the deny rule blocks the member\'s exec'),
        ('explain names the deny rule', 'pb policy explain names the deny rule (denied_by_rule)'),
        ('F18-04 who-can no longer lists the member', 'who-can no longer lists the member'),
        ('F18-04 a personal deny turns the machine off for its owner too', 'a deny rule beats the owner, and explain names it'),
        ('F18-04 what-can has no exec on the machine for the member', 'what-can has no exec for the member'),
        ('F18-04 explain on a draft without the deny allows the member', 'explain on a draft without the deny allows'),
        ('F18-08 a member reads the policy and cannot edit everything', 'a member reads the policy, cannot edit all'),
        ("F18-08 a member cannot add a rule on another member's machine", 'a member cannot add a rule on another\'s machine'),
        ('F18-08 a member explains their own access', 'a member explains their own access'),
        ("F18-08 a member cannot explain someone else's access", 'a member cannot explain someone else\'s access'),
        ('restore the starting policy version', 'the starting policy version is restored'),
        ('F18-05 saves and restores are audit events', 'saves and restores are audit events'),
        ('unshare the machine', 'the machine is unshared')]
ENV_CHECKS = ('F18-07',)
DRAFTS_UNIX = 'rm -f /tmp/f18-deny-all.jsonc /tmp/f18-draft.jsonc'
DRAFTS_WINDOWS = "Remove-Item -Force -ErrorAction SilentlyContinue (Join-Path $env:TEMP 'f18-deny-all.jsonc'), (Join-Path $env:TEMP 'f18-draft.jsonc')"
ALLOW_BOUND = 150
SMOKE = 1500  # seconds one smoke script may run


def owner_command(subject):
    return 'windows' if subject.is_windows else S.ssh_prefix(subject)


def own_pac(url):
    """Paperboat's own PAC URL (hostd's loopback /proxy-<digest>.pac; privatepreviewproxy.publishPAC)."""
    return url.startswith('http://127.0.0.1:') and '/proxy-' in url and url.endswith('.pac')


def pac_snapshot(subject):
    """The OS auto-proxy state pb's hostd manages: {service: (url, enabled)} on macOS and Linux/GNOME,
    {'AutoConfigURL': value} on Windows. Mirrors privateproxyconfig's adapters (macos.go, linux.go, windows.go)."""
    if subject.is_windows:
        script = ("$k = 'HKCU:\\Software\\Microsoft\\Windows\\CurrentVersion\\Internet Settings'; "
                  "$v = (Get-ItemProperty -Path $k -Name AutoConfigURL -ErrorAction SilentlyContinue).AutoConfigURL; "
                  "if ($null -eq $v) { '<absent>' } else { $v }")
        return {'AutoConfigURL': subject.sh(script, timeout=60).ok().stdout.strip()}
    if subject.os == 'macos':
        services = subject.sh('networksetup -listallnetworkservices', timeout=60).ok().stdout.splitlines()
        snapshot = {}
        for line in services:
            name = line.strip()
            if not name or name.startswith('An asterisk') or name.startswith('*'):
                continue
            url, enabled = '', 'No'
            for row in subject.sh(f'networksetup -getautoproxyurl {shlex.quote(name)}', timeout=60).ok().stdout.splitlines():
                key, _, value = row.partition(':')
                if key.strip() == 'URL':
                    url = '' if value.strip() == '(null)' else value.strip()
                elif key.strip() == 'Enabled':
                    enabled = value.strip()
            snapshot[name] = (url, enabled)
        return snapshot
    desktop = subject.sh('echo "$XDG_CURRENT_DESKTOP|$DBUS_SESSION_BUS_ADDRESS"', timeout=60).ok().stdout.strip()
    current, bus = (desktop.split('|', 1) + [''])[:2]
    if 'GNOME' not in current.upper() or not bus:
        return {}  # linux.go supported(): no GNOME session to configure (ErrUnsupported), pb changes nothing
    mode = subject.sh('gsettings get org.gnome.system.proxy mode', timeout=60).ok().stdout.strip()
    url = subject.sh('gsettings get org.gnome.system.proxy autoconfig-url', timeout=60).ok().stdout.strip().strip("'\"")
    return {'gnome': (url, 'Yes' if mode.strip("'\"") == 'auto' else 'No')}


def pac_check(t, subject):
    """pb's own PAC (F9 private access): set in the OS while the service runs, the prior setting restored when it stops.
    Windows: the service hostd runs as LocalSystem outside the interactive session, so its adapter refuses
    (ErrUnsupported, windows.go check) and the user's AutoConfigURL must stay untouched. Linux: no GNOME desktop
    session on these hosts, so nothing is changed either (linux.go supported())."""
    def signed_in():
        return common.pb_json(t, subject, 'auth', 'status', '--json', timeout=60).get('signed_in') is True

    def has_own_pac(snapshot):
        return any(isinstance(value, tuple) and own_pac(value[0]) for value in snapshot.values())

    stopped = False
    try:
        subject.clean_stop()
        stopped = True
        t.wait_until(lambda: not has_own_pac(pac_snapshot(subject)), 120, 'pb PAC gone after the service stop')
        prior = pac_snapshot(subject)
        subject.daemon_start()
        stopped = False
        t.wait_until(signed_in, 300, 'the machine signed in again after the service start')
        if subject.os == 'macos' or 'gnome' in prior:
            t.wait_until(lambda: has_own_pac(pac_snapshot(subject)), 300, 'pb PAC set in the OS while pb runs')
            running = pac_snapshot(subject)
            for name, (url, enabled) in prior.items():
                if enabled == 'Yes' and not own_pac(url):
                    t.equal(running.get(name), (url, enabled), f'{name}: a company PAC is left in place')
                else:
                    got_url, got_enabled = running.get(name, ('', ''))
                    t.check(got_enabled == 'Yes' and own_pac(got_url),
                            f'{name}: pb PAC is set while pb runs, got url={got_url!r} enabled={got_enabled!r}')
            t.note('pac_prior', str(sorted(prior)))
        elif subject.is_windows:
            t.equal(pac_snapshot(subject), prior,
                    'AutoConfigURL stays as it was: a LocalSystem hostd cannot set the interactive user\'s PAC')
            t.note('pac_windows', 'unchanged by design (ErrUnsupported for a LocalSystem hostd)')
        else:
            t.note('pac_linux', 'no GNOME desktop session on this host: ErrUnsupported, OS proxy untouched')
        subject.clean_stop()
        stopped = True
        t.wait_until(lambda: pac_snapshot(subject) == prior, 300, 'the prior OS auto-proxy state restored')
        t.equal(pac_snapshot(subject), prior, 'the OS auto-proxy state after pb stops')
    finally:
        if stopped:  # the check stops the service twice; the steps after it need it running (signed_in alone would not say)
            subject.daemon_start()
            t.wait_until(signed_in, 300, 'the machine signed in again for the steps after the PAC check')


def echo_origin(peer):
    """A TCP echo server on the peer's loopback; -> its port. Stopped by the peer's cleanup of its workdir processes."""
    script = peer.path(peer.workdir, 'echo.py')
    peer.write(script, (b'import socketserver\nclass H(socketserver.BaseRequestHandler):\n    def handle(self):\n'
                        b'        while True:\n            d = self.request.recv(65536)\n            if not d: break\n'
                        b'            self.request.sendall(d)\n'
                        b'socketserver.ThreadingTCPServer.daemon_threads = True\n'
                        b's = socketserver.ThreadingTCPServer(("127.0.0.1", 0), H)\n'
                        b'open("port", "w").write(str(s.server_address[1]))\ns.serve_forever()\n'))
    port = peer.sh(f'cd {shlex.quote(peer.workdir)} && rm -f port && (nohup python3 echo.py >echo.log 2>&1 </dev/null & echo $! >echo.pid); '
                   'for i in $(seq 50); do [ -s port ] && break; sleep 0.2; done; cat port', timeout=60).ok().stdout.strip()
    pid = peer.sh(f'cat {shlex.quote(peer.workdir)}/echo.pid').stdout.strip()
    return int(port), pid


@golden('G-36', title='Access: private local access, workspace policy with a deny rule, machine tags, scoped API tokens',
        platforms=P.HOSTS,
        asserts=['from the machine under test, the target machine opens at https://<port>.<machine>.<local domain> and '
                 'https://<machine>.<local domain>:<port> with trusted HTTPS, and raw TCP works on its 127.100.x address and '
                 'through `pb access machine --port --listen`',
                 'the OS auto-proxy (PAC) pb sets for private access is present while pb runs and the prior OS '
                 'setting is restored when it stops (on Windows and on Linux without a desktop session it must stay '
                 'untouched)',
                 '`pb access tunnel` opens a private tcp_private route by route id and by tunnel id, exchanges exact bytes and '
                 'closes its listener; its refusals and help read right',
                 '`pb policy get/set/test/explain/versions/restore/schema` and `pb api-token create/list/revoke` work on the '
                 'personal workspace policy',
                 'a deny rule in a team policy blocks a member\'s exec that a grant allowed, `pb policy explain` names the rule, '
                 'and after the policy is restored a grant lets the member run a command again',
                 '`pb machine tag add/remove/set`, `pb machine list --tag` and `pb status` agree with the policy file',
                 'an API token scoped to exec on one machine (and on a tag) works there and sees no other machine, the use is '
                 'attributed to it, and revoking or removing the tag ends it'],
        timeout=3300, needs=['account:2', 'team', 'devices:4', 'browser'],
        breaks={'target-offline': 'the target machine is switched off before the local access and private tunnel checks',
                'owner-logged-out': 'the machine under test is signed out before the policy, tag and token checks'})
def run(t):
    owner, member = t.account('owner'), t.account('member')
    peer = t.machine(owner, 'peer', platform=P.LINUX)
    holder = t.machine(owner, 'holder', platform=P.LINUX)
    teammate = t.machine(member, 'teammate', platform=P.LINUX)
    with t.setup('pb login on the peer, the token holder and the teammate, and a team with the member in it'):
        for machine, account in ((peer, owner), (holder, owner), (teammate, member)):
            common.sign_in(t, machine, account)
        # policy_token.py leaves the holder signed in with a revoked token: sign it out so nothing stale stays on the host
        t.cleanup(lambda: holder.pb('auth', 'logout', timeout=60), 'sign the token holder out')
        from e2e.fixtures import teams
        team = teams.create_with_member(t, owner, member)
    subject = t.machine(owner, 'subject')  # last: on macOS and Windows it is that machine
    with t.setup('pb login on the machine under test'):
        common.sign_in(t, subject, owner)
    windows = subject.is_windows
    staged = []
    # policy_team.py leaves its two policy drafts in the owner side's temp directory
    t.cleanup(lambda: subject.sh(DRAFTS_WINDOWS if windows else DRAFTS_UNIX, timeout=60), 'the policy drafts policy_team.py wrote')

    def directory():
        if not staged:
            staged.append(S.stage(subject))
        return staged[0]

    def run_script(script, *args, windows_args=None):
        """The smoke script on the machine under test (staged there, or through winhost for Windows): (exit code, output)."""
        if windows:
            return S.from_here(script, *(windows_args or args), environment=S.windows_environment(subject), timeout=SMOKE)
        done = S.on_device(subject, directory(), script, *args, timeout=SMOKE)
        return done.code, done.output

    def local_access():
        only = ','.join(name for name, _ in LOCAL)
        controller = ('--controller', 'windows' if windows else 'local')
        code, text = run_script('local_access.py', *controller, '--target', peer.name, '--only', only)
        return S.Report.local_access(text, code)

    def private_tunnel():
        nonce = t.unique('g36')
        if windows:
            code, text = run_script('tunnel_private_access_windows.py', peer.name)
            return code, text
        http = peer.serve_http(nonce)
        echo, pid = echo_origin(peer)
        t.cleanup(lambda: peer.sh(f'kill {shlex.quote(pid)} 2>/dev/null; true'), 'the echo server on the peer')
        made = common.pb_json(t, peer, 'tunnel', 'create', t.unique('g36t'), '--port', str(http), '--private', '--wait',
                              '--timeout', '90s', '--json', timeout=180)
        tunnel = made['tunnel']['id']
        t.cleanup(lambda: g17_tunnel.confirmed(t, peer, 'tunnel', 'delete', tunnel), f'tunnel {tunnel}')
        added = common.pb_json(t, peer, 'tunnel', 'route', 'add', tunnel, '--name', 'echo', '--protocol', 'tcp_private',
                               '--to', f'tcp://127.0.0.1:{echo}', '--wait', '--timeout', '90s', '--json', timeout=180)
        return run_script('tunnel_private_access.py', '--tunnel', tunnel, '--route', added['route']['id'], '--nonce', nonce)

    def report(script, *args, **how):
        code, text = run_script(script, *args, **how)
        return S.Report(text, code)

    def machine_tags():
        if windows:
            return report('machine_tags.py', '--owner-cmd', 'windows', '--target', peer.name)
        return report('machine_tags.py', '--owner-cmd', 'bash -c', '--target', peer.name, '--pb', subject.pb_path)

    def from_here(script, *args):
        environment = S.windows_environment(subject) if windows else None
        code, text = S.from_here(script, *args, environment=environment, timeout=SMOKE)
        return S.Report(text, code)

    def scoped_tokens():
        return from_here('policy_token.py', '--allowed', peer.name, '--other', subject.name, '--pb', '/usr/local/bin/pb',
                         '--owner-cmd', owner_command(subject), '--token-cmd', S.ssh_prefix(holder))

    def team_deny():
        return from_here('policy_team.py', '--team', team.id, '--machine-id', subject.machine_id, '--machine-name', subject.name,
                         '--owner-cmd', owner_command(subject), '--owner-pb', '/usr/local/bin/pb', '--member-cmd', S.ssh_prefix(teammate))

    local, tunnel = S.Lazy(local_access), S.Lazy(private_tunnel)
    policy, tags = S.Lazy(lambda: report('policy_cli.py', peer.name)), S.Lazy(machine_tags)
    tokens, deny = S.Lazy(scoped_tokens), S.Lazy(team_deny)

    if t.broken('target-offline'):
        peer.go_offline()
    for name, title in LOCAL:
        with t.step(f'F9 local access: {title}', independent=True):
            local.get().judge(t, name)

    def tunnel_result():
        code, text = tunnel.get()
        found = S.receipt(text)
        t.check(found, f'tunnel_private_access printed no receipt (exit {code}): {S.SECRET.sub("<redacted>", text)[-S.KEPT:]!r}')
        return found

    with t.step('C126 pb access tunnel: help names the loopback listener', independent=True):
        t.check(tunnel_result().get('help') is True, f'help check: {tunnel_result()}')
    with t.step('C126 pb access tunnel: no argument, a listener that is no IP address and an unknown route are refused', independent=True):
        errors = tunnel_result().get('errors') or []
        t.check(len(errors) == 3 and all(item.get('status') == 'PASS' for item in errors), f'refusals: {errors}')
    for number, how in enumerate(('route id', 'tunnel id')):
        with t.step(f'C126 pb access tunnel by {how}: exact bytes through the private route, listener closes', independent=True):
            sessions = tunnel_result().get('sessions') or []
            t.check(len(sessions) == 2, f'sessions: {sessions}')
            t.equal(sessions[number].get('status'), 'PASS', f'access by {how}: {sessions[number].get("reason")}')

    with t.step('the OS auto-proxy (PAC) for private access is set while pb runs and the prior setting restored when it stops',
                independent=True):
        pac_check(t, subject)

    if t.broken('owner-logged-out'):
        subject.pb('auth', 'logout', timeout=60)
    for group, script, items in ((policy, 'policy_cli.py', POLICY), (tags, 'machine_tags.py', TAGS)):
        for name, title in items:
            with t.step(f'F18 {title}', independent=True):
                group.get().judge(t, name)
        with t.step(f'{script} ended clean', independent=True):
            group.get().judge_all(t)
    for name, title in TOKEN:
        with t.step(f'F18-06 scoped API token: {title}', independent=True):
            tokens.get().judge(t, name)
    with t.step('policy_token.py ended clean', independent=True):
        tokens.get().judge_all(t)
    for name, title in DENY:
        with t.step(f'F18-02 team policy: {title}', independent=True):
            deny.get().judge(t, name)
    with t.step('policy_team.py ended clean', independent=True):
        deny.get().judge_all(t, ignore=ENV_CHECKS)  # the F18-07 team ENV checks need a team vault this row does not make

    with t.step('allowing again: after the policy is restored a grant lets the member run a command', independent=True):
        allow_again(t, subject, teammate, team)


def allow_again(t, subject, teammate, team):
    """The smoke restores the team policy and unshares the machine; share and grant again, the member's exec works."""
    def generation():
        return str(common.pb_json(t, subject, 'team', 'get', team.id, '--json', timeout=60)['generation'])
    marker = t.unique('allowed')
    common.pb_json(t, subject, 'team', 'machine', 'share', team.id, subject.machine_id, '--generation', generation(),
                   '--json', timeout=90)
    t.cleanup(lambda: subject.pb('team', 'machine', 'unshare', team.id, subject.machine_id, '--generation', generation(),
                                 '--json', timeout=90), f'unshare {subject.name} from {team.id}')
    common.pb_json(t, subject, 'team', 'machine', 'grant', team.id, subject.machine_id, '--all-members', '--capability',
                   'exec', '--active', '--generation', generation(), '--json', timeout=90)

    def runs():
        done = teammate.pb('exec', '--workspace', team.id, subject.name, '--', 'echo', marker, timeout=120)
        assert done.code == 0 and marker in done.stdout, f'exit {done.code}: {(done.stderr or done.stdout)[-300:]}'
        return True
    t.wait_until(runs, ALLOW_BOUND, 'the member\'s exec to work after the grant', interval=6)
