"""Cut one golden Linux machine off from some public addresses, the way a node that stopped answering looks from there.
Nothing touches the node: the rules are on the test machine only.

A block is two nftables tables that drop every packet to the addresses as it leaves the interface (netdev egress hook)
and every packet from them as it arrives. Unlike a drop in the output hook it fails no send, so the product sees what
it would see from a dead node, not a local error.

- Only on a golden host (the wipe guard), and only addresses that `clashes` finds free: never one the machine or the
  controller needs (API, console, download, DNS, gateway, any ssh connection, the controller's way in).
- Before anything runs on the machine, the controller records the block (state_dir). The record goes only when the
  machine has shown the tables are gone.
- Before the first rule, the machine arms a timer that runs the removal itself after `ttl` seconds.
- Removed by the body (blocked), again by the cell's cleanup (also on SIGTERM), and by the run process for a cell that
  died (recover). A host with a record left is not handed back (devices.py) and no later cell takes it until the
  removal is verified (sweep).
"""
import contextlib
import ipaddress
import json
import os
from pathlib import Path
import secrets
import shlex
import socket
import time
from urllib.parse import urlsplit

from e2e.core import config, verdict as V
from e2e.fixtures import pool
from e2e.platforms import guard

TTL = 600          # the machine's own timer: longer than any row keeps a block, short enough to free a lost host
ATTEMPTS = 3
RETRY_PAUSE = 5


def state_dir():
    return Path(os.environ.get('E2E_NETBLOCK_STATE') or Path.home() / '.local/state/pbe2e-golden/netblocks')


def normal(address):
    """One spelling per address: no brackets, zone or resolver suffix; an IPv4-mapped IPv6 address is the IPv4 one."""
    value = ipaddress.ip_address(str(address).strip().strip('[]').split('%')[0].split('#')[0].strip('[]'))
    mapped = getattr(value, 'ipv4_mapped', None)
    return str(mapped or value)


def family(address):
    return ipaddress.ip_address(address).version


# ---- the scripts that run on the machine, as root

def _script_path(tag):
    return f'/var/tmp/pbe2e-block-{tag}.sh'


def _table(tag):
    return f'pbe2e_{tag}'  # one name, in the netdev family (what leaves) and the inet family (what arrives)


def _unit(tag):
    return f'pbe2e-unblock-{tag}'


def removal_script(entry):
    """Delete this block's two tables. Harmless when they are not there; says nothing about success."""
    table = _table(entry['tag'])
    return '\n'.join(['#!/bin/sh',
                      f'nft delete table netdev {table} 2>/dev/null',
                      f'nft delete table inet {table} 2>/dev/null',
                      'exit 0', ''])


def verify_script(entry):
    """Print GONE and exit 0 only when the rule set was read and holds neither table of this block."""
    return '\n'.join([
        'set -u',
        'command -v nft >/dev/null || { echo "UNKNOWN no nft"; exit 3; }',
        'tables=$(nft list tables) || { echo "UNKNOWN tables"; exit 3; }',
        f'if echo "$tables" | grep -Eq "^table (netdev|inet) {_table(entry["tag"])}$"; then echo LEFT; exit 1; fi',
        'echo GONE'])


def _rules(entry, side):
    """One drop rule per address, on its destination (side 'daddr') or its source ('saddr')."""
    return [f'    {"ip" if family(address) == 4 else "ip6"} {side} {address} counter drop'
            for address in entry['addresses']]


def apply_script(entry):
    """Arm the machine's own removal timer, then load both tables in one nft transaction. Ends with BLOCKED."""
    tag, script, table, unit = entry['tag'], _script_path(entry['tag']), _table(entry['tag']), _unit(entry['tag'])
    addresses = ' '.join(shlex.quote(address) for address in entry['addresses'])
    lines = [
        'set -eu',
        'command -v nft >/dev/null',
        'command -v systemd-run >/dev/null',
        'umask 077',
        f"cat > {script} <<'PBE2E_REMOVE'",
        removal_script(entry) + 'PBE2E_REMOVE',
        f'systemd-run --quiet --collect --unit={unit} --timer-property=AccuracySec=1s '
        f'--on-active={int(entry["ttl"])}s /bin/sh {script}',
        f'systemctl is-active --quiet {unit}.timer',
        # every interface a packet to these addresses can leave by: the default routes' and each address's own
        'devs=$({ ip -o route show default; ip -o -6 route show default 2>/dev/null || true; '
        f'for address in {addresses}; do ip -o route get "$address" 2>/dev/null || true; done; }} '
        '| sed -n "s/.* dev \\([^ ]*\\).*/\\1/p" | sort -u)',
        '[ -n "$devs" ]',
        '{',
        # the netdev egress hook: unlike a drop in the output hook, no send fails, as with a node that is dead; and it
        # runs before any tc filter, which on some hosts ends the egress classification before ours could
        f'  echo "table netdev {table} {{"',
        '  number=0',
        '  for dev in $devs; do',
        '    echo "  chain out$number {"',
        '    echo "    type filter hook egress device \\"$dev\\" priority 0; policy accept;"',
        *(f'    echo "{rule}"' for rule in _rules(entry, 'daddr')),
        '    echo "  }"',
        '    number=$((number + 1))',
        '  done',
        '  echo "}"',
        f'  echo "table inet {table} {{"',
        '  echo "  chain in {"',
        '  echo "    type filter hook input priority -300; policy accept;"',
        *(f'  echo "{rule}"' for rule in _rules(entry, 'saddr')),
        '  echo "  }"',
        '  echo "}"',
        '} | nft -f -',
        'for dev in $devs; do echo "DEV $dev"; done',
        'echo BLOCKED']
    return '\n'.join(lines)


def present_script(entry):
    """PRESENT only when every address still has its rule in both directions."""
    table = _table(entry['tag'])
    lines = ['set -u']
    for kind, side in (('netdev', 'daddr'), ('inet', 'saddr')):
        lines.append(f'rules=$(nft list table {kind} {table}) || {{ echo "MISSING {kind}"; exit 1; }}')
        for address in entry['addresses']:
            lines.append(f'echo "$rules" | grep -qF {shlex.quote(f"{side} {address} ")} '
                         f'|| {{ echo "MISSING {kind} {address}"; exit 1; }}')
    return '\n'.join(lines + ['echo PRESENT'])


def as_root(script):
    return 'sudo -n sh -c ' + shlex.quote(script)


def manual_command(entry):
    return f"ssh {entry['alias']} 'sudo -n sh {_script_path(entry['tag'])}'"


def loud(entry, why):
    return (f"A NETWORK BLOCK MAY STILL BE ON {entry['host']} (addresses {', '.join(entry['addresses'])}). "
            f"Remove it with: {manual_command(entry)} (if that file is gone, reboot the machine; its own timer also "
            f"removes it {entry['ttl']}s after it was set). Why: {why}")


# ---- the controller's records

def record_path(entry):
    return state_dir() / f"{entry['host']}-{entry['tag']}.json"


def _record(entry):
    state_dir().mkdir(parents=True, exist_ok=True, mode=0o700)
    descriptor = os.open(record_path(entry), os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(descriptor, 'w') as output:
        output.write(json.dumps(entry) + '\n')
        output.flush()
        os.fsync(output.fileno())


def pending(host=None, cell=None):
    """The blocks not yet shown gone, of one host or one cell directory. A record that cannot be read is loud."""
    found = []
    for path in sorted(state_dir().glob('*.json')):
        try:
            entry = json.loads(path.read_text())
            assert {'host', 'alias', 'tag', 'addresses', 'ttl', 'cell'} <= set(entry)
        except (OSError, ValueError, AssertionError):
            if host is None or path.name.startswith(f'{host}-'):
                raise V.SetupError(f'unreadable network block record {path}: check that machine by hand, then delete it')
            continue
        if (host is None or entry['host'] == host) and (cell is None or entry['cell'] == str(cell)):
            found.append(entry)
    return found


def lift(entry, run, pause=None):
    """Remove one block through run(root_script) -> Result and drop its record, only once the machine shows its tables
    are gone. Raises AssertionError with the loud message when that cannot be shown."""
    why = 'the removal was not attempted'
    for attempt in range(ATTEMPTS):
        try:
            run(removal_script(entry))
            done = run(verify_script(entry))
            if done.code == 0 and done.stdout.strip().splitlines()[-1:] == ['GONE']:
                # only now: stop the timer and drop the files; a timer left behind only repeats a harmless removal
                run(f'systemctl stop {_unit(entry["tag"])}.timer 2>/dev/null; rm -f {_script_path(entry["tag"])}')
                record_path(entry).unlink(missing_ok=True)
                return
            why = f'after the removal the machine answered {done.code}: {done.stdout.strip()[-200:]!r}'
        except Exception as problem:  # a host that stopped answering is "not verified", never "gone"
            why = f'{type(problem).__name__}: {str(problem)[:300]}'
        if attempt + 1 < ATTEMPTS:
            (pause or time.sleep)(RETRY_PAUSE)
    raise AssertionError(loud(entry, why))


def _over_ssh(host):
    return lambda script: host.run(as_root(script), timeout=90)


def sweep(host, name, log=lambda text: None):
    """Before a cell uses `name`: a block an earlier cell left must be verified gone, else the host is refused."""
    for entry in pending(host=name):
        guard.require_wipeable(host)
        try:
            lift(entry, _over_ssh(host))
        except AssertionError as problem:
            raise V.SetupError(str(problem)) from None
        log(f'removed a network block an earlier cell left on {name}')


def recover(directory, announce=lambda text: None):
    """For the run process, after a cell's process ended: lift what the cell left. Returns the loud messages."""
    try:
        left = pending(cell=directory)
    except V.SetupError as problem:
        return [str(problem)]
    failed = []
    for entry in left:
        try:
            host = pool.golden_host(entry['host'])
            guard.require_wipeable(host)
            lift(entry, _over_ssh(host))
            announce(f'removed the network block a dead cell left on {entry["host"]}')
        except Exception as problem:
            message = str(problem) if isinstance(problem, AssertionError) else loud(entry, f'{type(problem).__name__}')
            announce(message)
            failed.append(message)
    return failed


# ---- what may be blocked

def protected_names():
    """The services a golden machine and the controller must keep reaching."""
    named = {'API': config.api_url(), 'console': config.console_origin(), 'download': config.install_url()}
    found = {}
    for what, url in named.items():
        host = urlsplit(url).hostname
        if not host:
            raise V.SetupError(f'cannot tell the {what} host from its configured URL')
        found[what] = host
    return found


def _read_script(names):
    lines = [f'for name in {" ".join(shlex.quote(name) for name in names)}; do',
             '  found=$(getent ahosts "$name") || { echo "unresolved $name"; continue; }',
             '  echo "$found" | awk -v name="$name" \'{print "name", name, $1}\'',
             'done',
             'awk \'/^nameserver/{print "dns", $2}\' /etc/resolv.conf',
             'if command -v resolvectl >/dev/null; then resolvectl dns 2>/dev/null | sed -n "s/^[^:]*: *//p" '
             '| tr " " "\\n" | sed -n "s/^\\([0-9a-fA-F].*\\)/dns \\1/p"; fi',
             '{ ip -o route show default; ip -o -6 route show default; } | sed -n "s/.* via \\([^ ]*\\).*/gateway \\1/p"',
             # the machine's own ssh connections, both ways: the controller's and, on a pool runner, the jump host's
             'sudo -n ss -Htnp state established | awk \'/"ssh/ {print "ssh", $4}\'',
             'echo end']
    return '\n'.join(lines)


def needed_by(device, names):
    """{address: why} for everything `device` must keep reaching. Anything that cannot be read refuses the block."""
    done = device.sh(_read_script(sorted(set(names.values()))), timeout=90)
    lines = [line.split() for line in done.stdout.splitlines() if line.split()]
    if done.code or not lines or lines[-1] != ['end']:
        raise V.SetupError(f'no block: what {device.label} must keep reaching cannot be read (exit {done.code})')
    if any(line[0] == 'unresolved' for line in lines):
        missing = ', '.join(line[1] for line in lines if line[0] == 'unresolved')
        raise V.SetupError(f'no block: {device.label} cannot resolve {missing}')
    what = {host: kind for kind, host in names.items()}
    needed, seen = {}, set()
    try:
        for line in lines[:-1]:
            kind = line[0]
            seen.add(kind)
            if kind == 'name':
                needed.setdefault(normal(line[2]), f'the {what.get(line[1], "service")} host, as {device.label} resolves it')
            elif kind == 'dns':
                needed.setdefault(normal(line[1]), f'a DNS server of {device.label}')
            elif kind == 'gateway':
                needed.setdefault(normal(line[1]), f'the gateway of {device.label}')
            elif kind == 'ssh':
                needed.setdefault(normal(line[1].rsplit(':', 1)[0]), f'an ssh connection of {device.label}')
    except (ValueError, IndexError):
        raise V.SetupError(f'no block: an address {device.label} needs cannot be parsed') from None
    for kind, label in (('name', 'its service addresses'), ('dns', 'its DNS servers'), ('ssh', 'its ssh connections')):
        if kind not in seen:
            raise V.SetupError(f'no block: {device.label} did not show {label}')
    return needed


def _controller_addresses(host):
    try:
        return {normal(item[4][0]) for item in socket.getaddrinfo(host, None, proto=socket.IPPROTO_TCP)}
    except (OSError, ValueError):
        raise V.SetupError(f'no block: the controller cannot resolve {host}') from None


def needed(devices, names):
    """What the given machines and the controller must keep reaching."""
    found = {}
    for device in devices:
        found.update(needed_by(device, names))
    for kind, host in names.items():
        for address in _controller_addresses(host):
            found.setdefault(address, f'the {kind} host, as the controller resolves it')
    for device in devices:
        for address in _controller_addresses(guard.configured_hostname(device.host.alias)):
            found.setdefault(address, f"the controller's way to {device.label}")
    return found


def clashes(addresses, keep):
    """Why these addresses may not be blocked; [] when they may."""
    found = []
    for address in addresses:
        if address in keep:
            found.append(f'{address} is also {keep[address]}')
        elif not ipaddress.ip_address(address).is_global:
            found.append(f'{address} is not a public address')
    return found


def resolve(device, names):
    """The addresses `device` resolves `names` (host names or literal addresses) to."""
    found = []
    for name in names:
        done = device.sh(f'getent ahosts {shlex.quote(name)}', timeout=60)
        addresses = [line.split()[0] for line in done.stdout.splitlines() if line.split()]
        if done.code or not addresses:
            raise V.SetupError(f'{device.label} cannot resolve {name}')
        found += [normal(address) for address in addresses]
    return list(dict.fromkeys(found))


def reaches(device, address, port=443):
    """Whether a TCP connection from `device` to address:port opens within 5 s."""
    probe = (f'import socket,sys\ntry:\n socket.create_connection(({address!r}, {int(port)}), 5).close()\n'
             'except OSError:\n print("closed")\nelse:\n print("open")')
    done = device.sh('python3 -c ' + shlex.quote(probe), timeout=40)
    answer = done.stdout.strip()
    if done.code or answer not in ('open', 'closed'):
        raise V.SetupError(f'{device.label} cannot probe {address}:{port}: {done.output[-300:]}')
    return answer == 'open'


# ---- one block

class Block:
    def __init__(self, t, device, entry):
        self.t, self.device, self.entry = t, device, entry
        self.done = False

    def _run(self, script):
        return self.device.sh(as_root(script), timeout=90)

    def start(self):
        done = self._run(apply_script(self.entry))
        if done.code or done.stdout.strip().splitlines()[-1:] != ['BLOCKED']:
            raise V.SetupError(f'could not block {self.entry["addresses"]} on {self.device.label} (exit {done.code}): '
                               f'{done.output[-500:]}')
        devs = [line.split()[1] for line in done.stdout.splitlines() if line.startswith('DEV ')]
        self.t.log(f'blocked on {self.device.label} ({", ".join(devs)}): {", ".join(self.entry["addresses"])} '
                   f'({self.entry["why"]}); its own timer lifts it after {self.entry["ttl"]}s')

    def require_present(self):
        """A measurement under a block counts only if the block was there to its end."""
        done = self._run(present_script(self.entry))
        if done.code or done.stdout.strip().splitlines()[-1:] != ['PRESENT']:
            raise V.SetupError(f'the block on {self.device.label} was gone before the measurement ended: '
                               f'{done.stdout.strip()[-300:]!r}')

    def remove(self):
        if self.done:
            return
        lift(self.entry, self._run)
        self.done = True
        self.t.log(f'unblocked {self.device.label} (verified): {", ".join(self.entry["addresses"])}')


def make_entry(device, directory, addresses, why, ttl):
    return {'host': device.host.claimed_as, 'alias': device.host.alias, 'tag': secrets.token_hex(4),
            'addresses': [normal(address) for address in addresses], 'ttl': ttl,
            'cell': str(directory), 'why': why, 'pid': os.getpid(), 'at': int(time.time())}


@contextlib.contextmanager
def blocked(t, device, addresses, why, ttl=TTL):
    """`device` cannot exchange a packet with `addresses` inside the with. The caller has checked `clashes`."""
    guard.require_wipeable(getattr(device, 'host', None))
    entry = make_entry(device, t.dir, addresses, why, ttl)
    block = Block(t, device, entry)
    _record(entry)  # before the machine is touched: from here on someone is bound to lift it
    t.cleanup(block.remove, f'lift the network block on {device.label}')
    failed = False
    try:
        block.start()
        yield block
    except BaseException:
        failed = True
        raise
    finally:
        try:
            block.remove()
        except AssertionError as problem:
            if not failed:
                raise V.SetupError(str(problem)) from None
            t.log(str(problem))  # the body's own error stands; cleanup tries again and reports it
