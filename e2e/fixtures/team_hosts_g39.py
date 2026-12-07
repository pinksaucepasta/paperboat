"""G-39's second part: team machines with two accounts (team_two_account.py), run unchanged from the controller against
the cell's own machines, and one pb per computer (F23-01): the operator account and root use it, a second OS account
without administrator rights is refused.

team_two_account.py takes the owner's ssh destination and a command prefix for the member's machine, the machine ids to
share and approve, and the sections to skip. Its `suspension` section writes the server database (a SQL command on stdin),
which a golden cell never has, so that section is skipped here and named in the row's result."""
import re
import secrets
import shlex

from e2e.core import verdict as V
from e2e.fixtures import smoke_g39

TWO_ACCOUNT_SKIP = 'suspension'
PB = '/usr/local/bin/pb'
ANSWER_BOUND = 60  # a refusal answers at once; a command still waiting here is a hang
REFUSAL = re.compile(r'(?i)set up for|managed by')  # beside the operator's name: who to ask
CRASH = re.compile(r'(?m)^(panic:|fatal error:|goroutine \d+ \[)')
ROW = re.compile(r'^(PASS|FAIL)\s+(.+?)\s{2,}[0-9.]+s(?:\s{2,}(.*))?$')


def results(output):
    """[(verdict, name, detail)] of team_two_account.py's table: `PASS|FAIL  name  1.2s  detail`."""
    found = []
    for line in output.splitlines():
        match = ROW.match(line.strip())
        if match:
            found.append((match[1], match[2], match[3] or ''))
    return found


def two_account_arguments(team, owner, owner_machine_id, member_prefix, member_machine_id, member_pb):
    """owner is the owner's machine Device: its ssh alias is the --owner-ssh the script wants (it runs the system pb there)."""
    return ['--team', team, '--owner-ssh', owner.host.alias, '--machine', owner_machine_id, '--member-cmd', member_prefix,
            '--member-machine', member_machine_id, '--member-pb', member_pb, '--skip', TWO_ACCOUNT_SKIP]


def member_prefix(member_device):
    """The member's machine as team_two_account.py reaches it."""
    return smoke_g39.ssh_prefix(member_device)


def refused_commands(name):
    """What a second account may try: reading, signing in, setting up, the service, installing and removing."""
    return (('status',), ('login', '--no-browser'), ('setup', '--name', name), ('service', 'stop'), ('install',),
            ('uninstall', '--yes'))


class OtherUser:
    """A second OS account of the host, without administrator rights."""

    def __init__(self, t, device):
        self.t, self.device = t, device
        self.name = f'pbe2eb{secrets.token_hex(3)}'
        self.home = f'/home/{self.name}'

    def create(self):
        self.t.cleanup(self.remove, f'remove the throwaway user {self.name}')
        self.device.sh(f'sudo -n useradd -m -s /bin/bash {self.name}', timeout=120).ok()
        if self.device.sh(f'cd / && sudo -n -u {self.name} sudo -n true', timeout=60).code == 0:
            raise V.SetupError(f'{self.name} may sudo on this host: it is not an account without administrator rights')

    def pb(self, *args):
        words = ' '.join(shlex.quote(str(word)) for word in args)
        return self.device.sh(f'cd / && sudo -n -u {self.name} env -i HOME={self.home} PATH=/usr/local/bin:/usr/bin:/bin '
                              f'timeout {ANSWER_BOUND} {PB} {words} </dev/null 2>&1', timeout=ANSWER_BOUND + 60)

    def own_pb(self):
        """A pb, sign-in or enrollment of their own; the empty folders a command may make are none of these."""
        return self.device.sh(f"sudo -n find {self.home} \\( -name pb -o -path '*/credentials/*' -o "
                              "-name machine-registration.json -o -path '*/runtime/identity*' \\) ! -type d",
                              timeout=60).ok().stdout.split()

    def remove(self):
        done = self.device.sh(f'sudo -n pkill -9 -u {self.name}; sleep 1; sudo -n userdel -r {self.name} >/dev/null 2>&1; '
                              f'! id -u {self.name} >/dev/null 2>&1 && ! sudo -n test -e {self.home}', timeout=180)
        if done.code:
            raise AssertionError(f'LEFT BEHIND: the throwaway user {self.name} was not removed: {done.output[-600:]}')


def refusal_problem(code, output, operator):
    """Why this answer to the second account is not a clear refusal, or ''."""
    if CRASH.search(output):
        return 'crashed'
    if code == 124:
        return f'no answer within {ANSWER_BOUND} s'
    if code == 0:
        return 'was not refused'
    if operator not in output or not REFUSAL.search(output):
        return f'does not say that the computer is set up for {operator}'
    return ''


def one_pb_per_computer(t, account, machine):
    """F23-01 on the operator's paired machine. Everything is tried; every problem is reported together."""
    operator = machine.sh('id -un', timeout=60).ok().stdout.strip()
    machines = {item.get('id') for item in account.machines()}
    hostd = machine.hostd_state()['pid']
    other = OtherUser(t, machine)
    other.create()
    problems = []
    for args in refused_commands(t.unique('g39other')):
        done = other.pb(*args)
        why = refusal_problem(done.code, done.stdout, operator)
        if why:
            said = re.sub(r'https://\S+', '<url>', t.redact(done.stdout))[-300:]
            problems.append(f'the second user\'s pb {" ".join(args[:2])} {why} (exit {done.code}: {said!r})')
    left = other.own_pb()
    if left:
        problems.append(f'the second user now has a pb, sign-in or enrollment of their own: {left[:6]}')
    for who, done in (('the operator', machine.pb('status', timeout=90)),
                      ('root', machine.sh(f'sudo -n {PB} status', timeout=90))):
        if done.code:
            problems.append(f'pb status by {who} exit {done.code}: {done.output[-300:]!r}')
    added = {item.get('id') for item in account.machines()} - machines
    if added:
        problems.append(f'the account has new machine records: {sorted(added)}')
    now = machine.hostd_state()['pid']
    if now != hostd:
        problems.append(f'the operator\'s hostd changed from pid {hostd} to {now}')
    t.check(not problems, '; '.join(problems))
