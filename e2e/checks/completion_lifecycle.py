#!/usr/bin/env python3
"""F15-05: bash, zsh and fish completion scripts install on Unix, the PowerShell one on Windows (pb.exe on the device,
see winhost.py), and completion offers commands and machine names."""
import os
import argparse
import json
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile

import winhost

PB = winhost.pb_path()


def run(*args, timeout=60):
    result = winhost.pb_text(PB, args, timeout=timeout, stdin=subprocess.DEVNULL)
    return result.returncode, result.stdout


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('machine')
    args = parser.parse_args()
    scripts = {}
    for shell in ('bash', 'zsh', 'fish', 'powershell'):
        code, text = run('completion', shell)
        if code or len(text) < 500 or 'pb' not in text:
            raise RuntimeError(shell + ' completion script was not generated')
        scripts[shell] = text
    if winhost.device():
        powershell_registers(scripts['powershell'])
    else:
        unix_shells_accept(scripts)
    commands = run('__complete', '')[1]
    if not all(name in commands for name in ('exec', 'doctor', 'machine')):
        raise RuntimeError('root completion does not offer the main commands')
    missing = [name for name in ('exec', 'connect', 'ssh', 'ping', 'machine revoke')
               if args.machine not in run('__complete', *name.split(), '')[1]]
    if missing:
        raise RuntimeError('machine names are not completed for: ' + ', '.join(missing))
    registered = 'powershell_registered' if winhost.device() else 'bash_registered'
    print(json.dumps({'check': 'completion-lifecycle', 'status': 'PASS', 'machine': args.machine,
                      'scripts': sorted(scripts), registered: True, 'commands_complete': True,
                      'machine_names_complete': True}), flush=True)


def powershell_registers(script):
    """Loading the script in the device's PowerShell registers a completer that offers `exec` for `pb ex`."""
    device = winhost.device()
    with device.temp_dir('pb-completion') as directory:
        (directory / 'pb.ps1').write_text(script)
        if 'exec' not in device.completions(directory / 'pb.ps1', 'pb ex'):
            raise RuntimeError('PowerShell did not register the pb completion')


def unix_shells_accept(scripts):
    with tempfile.TemporaryDirectory(prefix='paperboat-completion-') as directory:
        bash = Path(directory) / 'pb.bash'
        bash.write_text(scripts['bash'])
        # Sourcing registers a completion function for pb in a real bash. The script needs bash-completion v2, which an
        # interactive shell loads from its rc file and this one does not, so it is loaded first (Homebrew's on macOS,
        # with Homebrew's bash: /bin/bash there is 3.2).
        shell = next((path for path in ('/opt/homebrew/bin/bash', '/usr/local/bin/bash') if os.access(path, os.X_OK)), 'bash')
        # the loader itself, not Homebrew's profile.d shim, which does nothing in a shell without a prompt
        loader = ('for f in /usr/share/bash-completion/bash_completion /opt/homebrew/share/bash-completion/bash_completion '
                  '/usr/local/share/bash-completion/bash_completion; do [ ! -r "$f" ] || { . "$f"; break; }; done; '
                  'source "$1" && complete -p pb')
        registered = subprocess.run([shell, '-c', loader, 'x', str(bash)], capture_output=True, text=True, timeout=30)
        if registered.returncode or ' pb' not in registered.stdout:
            raise RuntimeError('bash did not register the pb completion')
        if shutil.which('fish'):
            fish = Path(directory) / 'pb.fish'
            fish.write_text(scripts['fish'])
            if subprocess.run(['fish', '-c', 'source ' + str(fish)], capture_output=True, timeout=30).returncode:
                raise RuntimeError('fish rejected the completion script')
        else:
            print('SKIP fish syntax check: fish is not installed', file=sys.stderr)
        if shutil.which('zsh'):
            zsh = Path(directory) / '_pb'
            zsh.write_text(scripts['zsh'])
            if subprocess.run(['zsh', '-n', str(zsh)], capture_output=True, timeout=30).returncode:
                raise RuntimeError('zsh rejected the completion script')
        else:
            print('SKIP zsh syntax check: zsh is not installed', file=sys.stderr)


if __name__ == '__main__':
    main()
