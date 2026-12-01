"""One throwaway user's sudo rule on a wipeable golden Mac: they must type their password, as on a person's Mac.

The pool's runners let every new administrator sudo without one. sudo takes the last rule that matches, and reads
/etc/sudoers.d in name order where /etc/sudoers includes it, so a file that sorts last and names only that user wins
over a NOPASSWD rule before it. Nothing else of sudo's configuration is touched. What proves it won is sudo itself:
`sudo -n` as that user has to say a password is required.

A cell notes the file in its own directory before it installs it, and forgets it once it is seen gone, so the run's
process can remove what a killed cell left (sweep)."""
import json
from pathlib import Path
import re
import shlex

from e2e.core import verdict as V
from e2e.platforms import guard

NOTE = 'sudoers.json'
# the only paths this module ever removes as root
OWN_FILE = re.compile(r'/etc/sudoers\.d/zzzz_pbe2e[0-9a-f]{6}')
NEEDS_PASSWORD = 'a password is required'


def path_for(user):
    path = f'/etc/sudoers.d/zzzz_{user}'
    if not OWN_FILE.fullmatch(path):
        raise V.SetupError(f'not a throwaway user of this harness: {user[:60]!r}')
    return path


def install_script(user, path):
    """Checked by visudo where sudo does not read it yet, then moved into place: a broken file there would break sudo
    for the whole machine."""
    rule = shlex.quote(f'{user} ALL=(ALL) PASSWD: ALL')
    return ('set -e; new=$(sudo -n mktemp /var/tmp/pbe2e-sudoers.XXXXXX); trap \'sudo -n rm -f "$new"\' EXIT; '
            f'printf "%s\\n" {rule} | sudo -n tee "$new" >/dev/null; sudo -n chown 0:0 "$new"; '
            f'sudo -n chmod 0440 "$new"; sudo -n visudo -cf "$new"; sudo -n mv "$new" {path}')


# for the failure that says why it did not win: where sudoers.d is included, any NOPASSWD rule, and the files' order
WHY = ('echo "/etc/sudoers:"; sudo -n grep -nE "^[#@]include|NOPASSWD|authenticate|exempt_group" /etc/sudoers; '
       'echo "sudoers.d in the order sudo reads it:"; sudo -n env LC_ALL=C ls /etc/sudoers.d; true')


def password_required(device, user):
    done = device.sh(f'sudo -n -u {user} /usr/bin/sudo -n /usr/bin/true', timeout=60)
    return done.code != 0 and NEEDS_PASSWORD in str(done.output)


def skips_the_password(device, user):
    return device.sh(f'sudo -n -u {user} /usr/bin/sudo -n /usr/bin/true', timeout=60).code == 0


def require_password(t, device, user):
    path = path_for(user)
    (Path(t.dir) / NOTE).write_text(json.dumps({'host': str(device.host.claimed_as), 'file': path}))
    done = device.sh(install_script(user, path), timeout=90)
    if done.code:
        raise V.SetupError(f'could not install the throwaway user\'s sudo rule: {str(done.output)[-600:]}')
    if not password_required(device, user):
        why = str(device.sh(WHY, timeout=60).output)
        raise V.SetupError('sudo still does not ask the throwaway user for a password, so the prompt a person gets '
                           f'cannot be shown here. {why[-1500:]}')


def remove(run, directory, user):
    """Removes the user's rule and sees it gone. run(script, timeout=) is the machine's shell."""
    path = path_for(user)
    done = run(f'sudo -n rm -f {path}; ! sudo -n test -e {path}', timeout=90)
    if done.code:
        raise AssertionError(f'LEFT BEHIND: {path} was not removed: {str(done.output)[-400:]}')
    (Path(directory) / NOTE).unlink(missing_ok=True)


def sweep(directory, announce, golden_host=None):
    """After the cell's process has ended: the rule it noted and did not forget is removed from that Mac. -> None, or
    what to say is left behind."""
    note = Path(directory) / NOTE
    if not note.is_file():
        return None
    try:
        data = json.loads(note.read_text())
        path = data['file']
        if not OWN_FILE.fullmatch(path):
            raise ValueError(f'not a file of this harness: {path[:80]!r}')
        if golden_host is None:
            from e2e.fixtures import pool
            golden_host = pool.golden_host
        host = golden_host(data['host'])
        guard.require_wipeable(host)
        remove(lambda script, timeout: host.run(script, timeout=timeout), directory, path.rsplit('zzzz_', 1)[1])
    except Exception as problem:
        message = f'LEFT BEHIND: the throwaway sudo rule noted in {note} may still be there: {problem}'[:600]
        announce(message)
        return message
    announce(f'removed {path} from {data["host"]}: its cell did not')
    return None
