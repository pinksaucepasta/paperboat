"""G-39's second part: team machines with two accounts (team_two_account.py) and two accounts on one host
(multi_account_host.sh), run unchanged from the controller against the cell's own machines.

team_two_account.py takes the owner's ssh destination and a command prefix for the member's machine, the machine ids to
share and approve, and the sections to skip. Its `suspension` section writes the server database (a SQL command on stdin),
which a golden cell never has, so that section is skipped here and named in the row's result.
multi_account_host.sh takes a host whose own pb is the first account, the build to install in its containers and a
command on that host that runs pb signed in to a second account: here the profile `teammate_login.py` made for the
cell's second account."""
import re

from e2e.core import verdict as V
from e2e.fixtures import smoke_g39

TWO_ACCOUNT_SKIP = 'suspension'
TEAMMATE_ROOT = '.local/state/paperboat/device-smoke/teammate'  # teammate_profile.profile_root() on Linux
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
    """owner is the owner's machine Device: its ssh alias is the --owner-ssh the script wants (it runs ~/.local/bin/pb there)."""
    return ['--team', team, '--owner-ssh', owner.host.alias, '--machine', owner_machine_id, '--member-cmd', member_prefix,
            '--member-machine', member_machine_id, '--member-pb', member_pb, '--skip', TWO_ACCOUNT_SKIP]


def member_prefix(member_device, uid):
    """The member's machine as team_two_account.py reaches it: ssh, then the environment pb needs there."""
    return smoke_g39.ssh_prefix(member_device, f'XDG_RUNTIME_DIR=/run/user/{uid}')


def second_account_pb(home, pb=None):
    """What multi_account_host.sh calls MINT_B: pb of the teammate profile (its own HOME and XDG directories, its own
    config), as a command line that ssh runs on the host. The script splits it into words without quote removal, so it
    must hold no quote or space."""
    root = f'{home}/{TEAMMATE_ROOT}'
    words = [f'{name}={root}/{child}' for name, child in (
        ('HOME', 'home'), ('XDG_CONFIG_HOME', 'config'), ('XDG_DATA_HOME', 'data'), ('XDG_STATE_HOME', 'state'),
        ('XDG_CACHE_HOME', 'cache'))]
    command = ' '.join(['env', *words, pb or f'{home}/.local/bin/pb', '--config', f'{root}/config.json'])
    if not re.fullmatch(r'[A-Za-z0-9_./= -]+', command):
        raise V.SetupError(f'the second account\'s pb command has characters the script cannot pass on: {command!r}')
    return command


def multi_account_arguments(host_alias, binary, mint_b):
    return [host_alias, str(binary), mint_b]
