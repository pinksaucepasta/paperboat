"""G-39's second part: team machines with two accounts (team_two_account.py), run unchanged from the controller against
the cell's own machines.

team_two_account.py takes the owner's ssh destination and a command prefix for the member's machine, the machine ids to
share and approve, and the sections to skip. Its `suspension` section writes the server database (a SQL command on stdin),
which a golden cell never has, so that section is skipped here and named in the row's result."""
import re

from e2e.fixtures import smoke_g39

TWO_ACCOUNT_SKIP = 'suspension'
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
