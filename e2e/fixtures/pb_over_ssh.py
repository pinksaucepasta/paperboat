"""`python3 -m e2e.fixtures.pb_over_ssh ALIAS ARGS...` runs the pb of a pool host with ARGS, every argument intact.

tools/device-smoke/env_team_scopes.py takes its two pb commands as command lines (--owner-cmd, --member-cmd) and appends
the pb arguments. A plain `ssh host pb ...` would let the remote shell split them again (`--confirm "RESET ENV TEAM x"`),
so this quotes each one. stdin, stdout, stderr and the exit code are ssh's own."""
import os
import shlex
import sys

from e2e.platforms.linux import LinuxDevice
from e2e.platforms.ssh import SshHost


def remote_command(arguments):
    """The one remote shell string: the device's usual PATH and runtime directory, then pb with the arguments quoted."""
    quoted = ' '.join(shlex.quote(argument) for argument in arguments)
    return 'bash -c ' + shlex.quote(f'{LinuxDevice.PREP}exec {LinuxDevice.pb_path} {quoted}')


def main(argv):
    alias, arguments = argv[0], argv[1:]
    command = SshHost(alias).argv(remote_command(arguments))
    os.execvp(command[0], command)


if __name__ == '__main__':
    main(sys.argv[1:])
