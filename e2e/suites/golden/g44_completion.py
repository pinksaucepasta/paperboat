"""G-44: shell completion scripts generate and load for every shell, and completion offers commands and machine names.

Wraps tools/device-smoke/completion_lifecycle.py (bash, zsh, fish, PowerShell; `pb __complete` for commands and for the
machine names of `exec`, `connect`, `ssh`, `ping` and `machine revoke`) against this cell's own account and machines
(e2e/fixtures/smokerun.py)."""
from e2e.core import platforms as P
from e2e.core.meta import golden
from e2e.fixtures import smokerun
from e2e.suites.golden import common

# what completion_lifecycle.py itself needs: the bash it picks (Homebrew's on macOS, where /bin/bash is 3.2) at 4.2+, and the
# bash-completion v2 file it loads first (Debian/Ubuntu, then Homebrew on Apple silicon and Intel)
BASH_COMPLETION = ('b=bash; for f in /opt/homebrew/bin/bash /usr/local/bin/bash; do [ -x "$f" ] && { b=$f; break; }; done; '
                   '"$b" -c \'(( BASH_VERSINFO[0] > 4 || (BASH_VERSINFO[0] == 4 && BASH_VERSINFO[1] >= 2) ))\' || '
                   '{ echo "bash 4.2+ is needed for the pb bash script (macOS: brew install bash)" >&2; exit 1; }; '
                   'for f in /usr/share/bash-completion/bash_completion /opt/homebrew/etc/profile.d/bash_completion.sh '
                   '/usr/local/etc/profile.d/bash_completion.sh; do [ -r "$f" ] && exit 0; done; '
                   'echo "no bash-completion v2, which the pb bash script needs (apt install bash-completion)" >&2; exit 1')
# a hosted Mac has only the system's bash 3.2: both come from Homebrew, whose directory a non-login ssh does not have on PATH
MAC_BASH = ('[ -x /opt/homebrew/bin/bash ] && [ -r /opt/homebrew/etc/profile.d/bash_completion.sh ] || '
            'HOMEBREW_NO_AUTO_UPDATE=1 /opt/homebrew/bin/brew install -q bash bash-completion@2')


@golden('G-44', title='Shell completion: scripts for bash, zsh, fish, PowerShell; commands and machine names', platforms=P.HOSTS,
        asserts=['`pb completion bash|zsh|fish|powershell` each print a script, and the platform\'s shell accepts it (bash registers `pb`, PowerShell completes `pb ex`)',
                 '`pb __complete ""` offers exec, doctor and machine',
                 'the machine\'s name is offered after `pb exec`, `connect`, `ssh`, `ping` and `machine revoke`'],
        timeout=1500, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': "the client machine's own daemon (which holds the names completion offers) is stopped before the check"})
def run(t):
    account = t.account()
    directions = common.pairs(t, account)
    with t.setup('copy the smoke check to the client machines'):
        staged = {client.label: smokerun.stage(client, 'completion_lifecycle') for client, _ in directions}
        for client, _ in directions:
            if client.platform == P.MACOS:
                client.sh(MAC_BASH, timeout=600).ok()
            if not client.is_windows:
                client.sh(BASH_COMPLETION, timeout=60).ok()
    if t.broken('daemon-stopped'):
        directions[0][0].go_offline()

    for client, target in directions:
        with t.step(f'completion scripts, commands and machine names ({client.platform} -> {target.platform})', independent=True):
            # the names come from the client's own daemon, which learns of a new machine from the server's change stream
            t.wait_until(lambda: target.name in client.pb('__complete', 'exec', '', timeout=60).stdout, 120,
                         f"{client.label}'s daemon to know {target.name}", interval=5)
            found = smokerun.run(t, client, staged[client.label], 'completion_lifecycle', [target.name],
                                 'completion-lifecycle', 600)
            t.equal(found.get('scripts'), ['bash', 'fish', 'powershell', 'zsh'], 'shells whose script was generated')
            t.equal(found.get('machine'), target.name, 'machine the names were checked for')
            t.equal(found.get('powershell_registered' if client.is_windows else 'bash_registered'), True,
                    'the platform\'s shell registered the completion')
            t.equal([found.get('commands_complete'), found.get('machine_names_complete')], [True, True],
                    'commands and machine names complete')
