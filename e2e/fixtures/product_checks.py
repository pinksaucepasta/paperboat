"""What the product says in the places the 2026-12 fixes changed, as pure judges the golden rows call inside a step.
Each takes what a command or page printed and returns the problems (an empty list is a pass); the row decides how to fail.
Product wording read from integ/launch-batch: cli/internal/hostruntimecmd/main.go (machineNameTakenMessage),
console/lib/enrollment.ts (nameTakenProblem), cli/cmd/pb/install_trust.go, cli/internal/localdaemon/inventory.go,
cli/internal/daemoncmd/daemon_start.go, cli/internal/splitdns/pages.go."""
import json
import re
import secrets

NAME_TAKEN = re.compile(r'(?i)already in your account')
NAME_FIX = re.compile(r'pb pair --name|pb machine revoke')
DIALOG_TAKEN = re.compile(r'(?i)^A machine named (\S+) already exists in .+\. Choose another name\.$')


def name_refusal_problems(code, output):
    """A typed machine name that is taken is refused, saying so and naming a fix."""
    problems = []
    if code == 0:
        problems.append('pairing under a taken name succeeded')
    if code == 124:
        problems.append('the taken name was neither accepted nor refused in time')
    if not NAME_TAKEN.search(output):
        problems.append(f'the refusal does not say the name is already in the account: {output[-600:]!r}')
    if not NAME_FIX.search(output):
        problems.append(f'the refusal names no fix (pb pair --name <name> or pb machine revoke <name>): {output[-600:]!r}')
    return problems


def suffix_problems(taken, alias):
    """A hostname-derived name that is taken becomes `<name>-<n>`, never the taken name and never a failure."""
    if alias == taken:
        return [f'the new machine took the taken name {taken!r}']
    if not re.fullmatch(re.escape(taken) + r'-\d+', alias or ''):
        return [f'the derived name {alias!r} is not {taken}-<n>']
    return []


def dialog_problems(shown, taken):
    """Add machine's name field, live: the error names the taken name, the command is withheld (console_add_machine.mjs)."""
    found = DIALOG_TAKEN.match((shown.get('problem') or '').strip())
    problems = []
    if not found or found[1].lower() != taken.lower():
        problems.append(f'no live "already exists" error for {taken!r}: {shown.get("problem")!r}')
    if shown.get('command'):
        problems.append('the dialog still shows an install command for a taken name')
    if not shown.get('hint'):
        problems.append('the dialog does not say "Fix the name to get the command."')
    return problems


def approval_link_problems(link):
    """Without a token pb login prints the browser approval link (an https address with a code to approve)."""
    if not re.match(r'https://[^/\s]+/\S+', link or ''):
        return [f'pb login printed no https approval link: {link!r}']
    return []


def added_machines(account, before_ids):
    """The machines the account lists now that it did not list in `before_ids`."""
    return [m for m in account.machines() if m.get('id') not in before_ids]


def one_paste_pair(device, token, timeout=330):
    """What the installer's one-paste does when it is given a token (cli/tools/install.sh: `pb pair --enrollment-token-file
    FILE`, no --name): the token file is private and removed afterwards. -> Result of pb pair."""
    path = f'/root/.pbe2e-onepaste-{secrets.token_hex(4)}'
    device.sh(f'umask 077; cat > {path}', input=token, timeout=60).ok()
    try:
        return device.pb('pair', '--enrollment-token-file', path, '--json', timeout=timeout)
    finally:
        device.sh(f'rm -f {path}', timeout=30)


def json_in(text):
    """The last JSON object in a command's output, or {}."""
    for line in reversed((text or '').strip().splitlines()):
        try:
            value = json.loads(line)
        except ValueError:
            continue
        if isinstance(value, dict):
            return value
    return {}


TRUST_PENDING = re.compile(r"Browser HTTPS.*isn't set up")


def trust_verdict(report, status_text):
    """(state, problems) of the unapproved browser HTTPS certificate (cli/cmd/pb/install_trust.go browserTrustPendingMessage).
    state 'trusted': neither pb status nor pb doctor warns, so there is nothing to judge (the caller says the run proves
    nothing). state 'pending': both must warn and name `pb trust`; what one says and the other does not is a problem."""
    check = next((c for c in (report or {}).get('checks', []) if c.get('code') == 'machine_guard_version'), {})
    doctor_warns = bool(TRUST_PENDING.search(check.get('summary', '')))
    status_warns = bool(TRUST_PENDING.search(status_text or ''))
    if not doctor_warns and not status_warns:
        return 'trusted', []
    problems = []
    if not doctor_warns:
        problems.append(f'pb doctor does not warn that browser HTTPS is not set up (machine_guard_version: {check})')
    elif check.get('status') != 'warning' or 'pb trust' not in (check.get('recovery', '') + check.get('fix', '')):
        problems.append(f'pb doctor warns without a warning status or without naming `pb trust`: {check}')
    if not status_warns:
        problems.append('pb status does not warn that browser HTTPS is not set up')
    elif 'pb trust' not in status_text:
        problems.append(f'the pb status warning does not name `pb trust`: {status_text[-400:]!r}')
    return 'pending', problems


def trust_help_problems(code, text):
    if code != 0:
        return [f'pb trust --help exited {code}: {(text or "")[-300:]!r}']
    if 'browser https' not in (text or '').lower():
        return [f'pb trust --help does not describe browser HTTPS: {(text or "")[-300:]!r}']
    return []


def host_keys_shared_items(snapshot):
    """Every `host_keys_shared` health item of a `pb status --json` snapshot (the daemon's and each machine's)."""
    lists = [(snapshot or {}).get('health') or []] + [(m.get('health') or []) for m in (snapshot or {}).get('machines') or []]
    return [item for items in lists for item in items if item.get('code') == 'host_keys_shared']


def shared_keys_problems(snapshot, names):
    """Two machines of one account share sshd host keys (a cloned image): a plain, non-blocking warning that names the
    other machine and says pb ssh still works (cli/internal/localdaemon/inventory.go hostKeysSharedHealth)."""
    items = host_keys_shared_items(snapshot)
    if not items:
        return ['no host_keys_shared health item in pb status --json']
    problems = []
    for item in items:
        if item.get('severity') != 'warning':
            problems.append(f'the shared host keys are not a plain warning: {item.get("severity")!r}')
        if 'shares its SSH host keys with' not in item.get('title', '') or 'cloned image' not in item.get('title', ''):
            problems.append(f'the warning does not say the machine shares its SSH host keys: {item.get("title")!r}')
        if 'pb ssh works' not in item.get('recovery', '') or 'ssh-keygen -A' not in item.get('recovery', ''):
            problems.append(f'the warning does not say pb ssh works and how to give the machine its own keys: {item.get("recovery")!r}')
    if not any(name in item.get('title', '') for item in items for name in names):
        problems.append(f'the warning names neither machine {names}: {[i.get("title") for i in items]}')
    return problems


DAEMON_RUNNING = re.compile(r'(?i)paperboat daemon (is )?(already )?running')
DAEMON_ALREADY = re.compile(r'(?i)paperboat daemon is already running')


def daemon_start_problems(code, output, already):
    """`pb daemon start` (cli/internal/daemoncmd/daemon_start.go): exit 0 and it says the daemon runs; when it already ran
    it does nothing and says "The Paperboat daemon is already running."."""
    problems = []
    if code != 0:
        problems.append(f'pb daemon start exited {code}: {(output or "")[-600:]!r}')
    elif not DAEMON_RUNNING.search(output or ''):
        problems.append(f'pb daemon start does not say the daemon is running: {(output or "")[-600:]!r}')
    elif already and not DAEMON_ALREADY.search(output):
        problems.append(f'pb daemon start on a running daemon does not say it already runs: {(output or "")[-600:]!r}')
    return problems


def _first(pattern, text):
    found = re.search(pattern, text or '', re.S)
    return found[1].strip() if found else None


def access_page_problems(status, html, kind, domain, alias, port=None):
    """The styled local access pages (cli/internal/splitdns/pages.go): the bare local domain (kind 'root') lists the
    machines the gateway routes, each a <details> row that opens to its ports; <alias>.<domain> (kind 'machine') lists
    that machine's open ports. Both carry the brand lockup, the "Local access" tag and the "<title> · Paperboat" title."""
    html = html or ''
    problems = []
    if status != 200:
        problems.append(f'{kind} page answered {status}')
    title, heading = _first(r'<title>(.*?)</title>', html), _first(r'<h1>(.*?)</h1>', html)
    want = domain if kind == 'root' else alias
    if title != f'{want} · Paperboat':
        problems.append(f'title {title!r}, want {want + " · Paperboat"!r}')
    if heading != want:
        problems.append(f'heading {heading!r}, want {want!r}')
    if '<svg class="lockup"' not in html or 'aria-label="Paperboat"' not in html:
        problems.append('no Paperboat brand lockup')
    if '<span class="tag">Local access</span>' not in html:
        problems.append('no "Local access" tag in the header')
    if kind == 'root':
        if '<details' not in html or '<summary class="row">' not in html:
            problems.append('no machine dropdown (<details><summary>)')
        if alias not in html:
            problems.append(f'the machine {alias} is not listed')
        if f'href="https://{alias}.{domain}/"' not in html or 'All ports' not in html:
            problems.append(f'the dropdown has no "All ports" link to {alias}.{domain}')
    else:
        if 'Open ports on this machine' not in html and 'No open ports on' not in html:
            problems.append('the machine page lists no ports and shows no empty state')
        if port is not None:
            if f'Port {port}' not in html or f'href="https://{port}.{alias}.{domain}/"' not in html:
                problems.append(f'port {port} is not listed with its address {port}.{alias}.{domain}')
    return problems
