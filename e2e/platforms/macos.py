"""A real Mac over ssh (a macpool runner: every login runs in the GUI session, so launchd and the keychain work).
Same POSIX helpers as Linux; launchd instead of systemd."""
import shlex
import time

from e2e.core import verdict as V
from e2e.platforms import pblogs
from e2e.platforms.base import LIMIT
from e2e.platforms.linux import LinuxDevice


class MacDevice(LinuxDevice):
    os = 'macos'
    BINARIES = {'Darwin arm64': 'pb-darwin-arm64'}
    PREP = 'export PATH="/usr/local/bin:/opt/homebrew/bin:$PATH"; '  # sshd's own PATH has no /usr/local/bin
    AGENT = 'com.pinksaucepasta.paperboatd'

    def service_manager_state(self):
        """What launchd says about the daemon: {'label', 'pid', 'domain'}; empty when it is not loaded."""
        script = (f'out=$(sudo -n launchctl print "system/{self.AGENT}" 2>/dev/null) || exit 0; '
                  'echo "domain=system"; echo "$out" | sed -nE "s/^[[:space:]]*(pid|state) = (.*)$/\\1=\\2/p"')
        out = self.sh(script, timeout=60).ok().stdout
        state = dict(line.split('=', 1) for line in out.splitlines() if '=' in line)
        if state:
            state['label'] = self.AGENT
        return state

    # the host child is a process of the paperboatd LaunchDaemon, not a job: `pb daemon __host` (its `worker` child is
    # longer). `launchctl list` prints "PID status label", PID "-" without a process
    HOST = ('sudo -n launchctl list | grep -F "' + AGENT + '"; echo; '
            "ps -axo pid=,command= | awk '$(NF-1)==\"daemon\" && $NF==\"__host\" {print \"host \" $1}'")

    def host_state(self):
        out = self.sh(self.HOST, timeout=60).ok().stdout
        jobs = [fields for fields in (line.split() for line in out.split('\n\n')[0].splitlines())
                if len(fields) == 3 and fields[2] == self.AGENT]
        hosts = [int(line.split()[1]) for line in out.splitlines() if line.startswith('host ')]
        daemon = next((int(fields[0]) for fields in jobs if fields[0].isdigit() and int(fields[0]) > 0), 0)
        said = '; '.join(f'{label} pid={at} last exit={status}' for at, status, label in jobs)
        said = f'{said or "no " + self.AGENT + " job is loaded in the system domain"}; host child pids {hosts}'
        return {'pid': min(hosts, default=0) if daemon else 0, 'detail': said}

    # ---- switched off: launchd jobs, as "domain label plist"
    JOBS = r"""
uid=$(id -u)
for d in "gui/$uid" "user/$uid" system; do
  for label in $(sudo -n launchctl print "$d" 2>/dev/null | grep -oE 'com\.pinksaucepasta\.[A-Za-z0-9._-]+' | sort -u); do
    out=$(sudo -n launchctl print "$d/$label" 2>/dev/null) || continue
    path=$(printf '%s\n' "$out" | sed -n 's/^[[:space:]]*path = \(\/.*\)$/\1/p' | head -n 1)
    echo "$d $label $path"
  done
done
true
"""
    PROCESSES = 'for p in $( (pgrep -x pb; pgrep "^paperboat") 2>/dev/null); do echo "process $p $(ps -o command= -p $p | cut -c1-160)"; done; true'

    def _services(self):
        out = self.sh(self.JOBS, timeout=120).ok().stdout
        return [line.strip() for line in out.splitlines() if line.strip()]

    def running(self):
        return self._services() + [line for line in self.sh(self.PROCESSES, timeout=90).ok().stdout.splitlines() if line]

    @staticmethod
    def _job(entry):
        domain, label, *path = entry.split(' ', 2)
        return domain, label, path[0] if path else ''

    def _stop_services(self, services):
        without = [entry for entry in services if not self._job(entry)[2]]
        if without:
            raise V.SetupError(f'launchd jobs without a plist cannot be loaded again: {without}')
        script = '; '.join(f'sudo -n launchctl bootout {domain}/{label}' for domain, label, _ in map(self._job, services))
        self.sh(script + '; true', timeout=180)

    def _start_services(self, services):
        script = 'rc=0; ' + ''.join(f'sudo -n launchctl bootstrap {domain} {shlex.quote(path)} || {{ rc=$?; '
                                   f'echo "bootstrap {label} failed: $rc" >&2; }}; '
                                   for domain, label, path in map(self._job, services))
        result = self.sh(script + 'exit $rc', timeout=180)
        if result.code:
            self._start_failed(result, ''.join(f'echo "=== {label}"; sudo -n launchctl print {domain}/{label} 2>&1 | head -n 40; '
                                               for domain, label, _ in map(self._job, services))
                               + '/usr/bin/log show --last 5m --style compact --predicate \'process CONTAINS[c] "paperboat" OR '
                                 'eventMessage CONTAINS[c] "com.pinksaucepasta"\' 2>&1 | tail -n 200; true')

    def _not_started(self, services):
        loaded = {self._job(entry)[1] for entry in self._services()}
        return [entry for entry in services if self._job(entry)[1] not in loaded]

    def _kill_processes(self):
        self.sh('sudo -n pkill -9 -x pb; sudo -n pkill -9 "^paperboat"; true', timeout=60)

    def removal_streams(self, since):
        """launchd keeps no journal: paperboatd writes its log file (the LaunchDaemon's StandardOutPath), its host
        child ~/Library/Logs/Paperboat, and both are among the files."""
        return pblogs.posix_file_streams(lambda script, seconds: self.sh(pblogs.as_root(script), timeout=seconds))

    def collect(self, directory, since):
        start = shlex.quote(time.strftime('%Y-%m-%d %H:%M:%S+0000', time.gmtime(since)))
        self._collect(directory, {
            'log-show': f'/usr/bin/log show --start {start} --style compact --info '
                        f'--predicate \'process CONTAINS[c] "paperboat" OR process == "pb" OR eventMessage CONTAINS[c] "paperboat"\' '
                        f'2>&1 | tail -c {LIMIT}',
            'service': 'pb service status --json 2>&1; launchctl list | grep -i paperboat; sudo -n launchctl list | grep -i paperboat; true',
            'doctor': 'pb doctor --json 2>&1; true',
            'diagnostics': pblogs.as_root(pblogs.diagnostics_script()),
            'logs': pblogs.as_root(pblogs.log_files_script()),
            'processes': 'ps -axo pid,ppid,user,lstart,command | grep -iE "paperboat|[ /]pb( |$)" | grep -v grep; true',
            # every launchd job's state and the files it logs to (paperboatd), wherever they are
            'launchd': 'for p in "$HOME"/Library/LaunchAgents/*paperboat* /Library/LaunchAgents/*paperboat* /Library/LaunchDaemons/*paperboat*; do '
                       '[ -e "$p" ] || continue; l=$(basename "$p" .plist); case "$p" in /Library/LaunchDaemons/*) d=system;; *) d=gui/$(id -u);; esac; '
                       'echo "=== $d/$l ($p)"; sudo -n launchctl print "$d/$l" 2>&1 | grep -E "state =|pid =|runs =|last exit|reason|StandardOut|StandardErr|stdout path|stderr path" ; '
                       'for k in StandardOutPath StandardErrorPath; do f=$(sudo -n /usr/libexec/PlistBuddy -c "Print :$k" "$p" 2>/dev/null); '
                       '[ -n "$f" ] && { echo "== $k $f"; sudo -n tail -c 200000 "$f" 2>&1; }; done; done; true',
            'daemon-logs': 'sudo -n find /var/log /var/lib/paperboat /usr/local/var/log "/Library/Application Support/Paperboat" /Library/Logs/Paperboat "$HOME/Library/Logs/Paperboat" '
                           '-type f \\( -name "*paperboat*.log" -o -name "*paperboat*.err" -o -path "*aperboat*" -name "*.log" -o -path "*aperboat*" -name "*.ndjson" \\) 2>/dev/null '
                           '| head -40 | while read -r f; do echo "== $f"; sudo -n tail -c 400000 "$f"; done; true',
            'launchd-system-log': f'/usr/bin/log show --start {start} --style compact --info --predicate \'process == "launchd" AND eventMessage CONTAINS[c] "paperboat"\' 2>&1 | tail -c {LIMIT}',
        }, timeout=480)

    LEFTOVERS = r'''
for p in "$HOME/.local/bin/pb" /usr/local/bin/pb /opt/homebrew/bin/pb; do { [ -e "$p" ] || [ -L "$p" ]; } && echo "binary $p"; done
for d in "$HOME/Library/Application Support/Paperboat" "/Library/Application Support/Paperboat" /Library/PrivilegedHelperTools/Paperboat /Library/PrivilegedHelperTools/io.paperboat.machineguard /Library/PrivilegedHelperTools/com.pinksaucepasta.paperboat* /var/lib/paperboat "$HOME/.config/paperboat" /etc/paperboat; do
  sudo -n test -e "$d" && echo "state $d"; done
for f in /etc/bashrc /etc/zshenv; do sudo -n grep -qi "paperboat-env-hook" "$f" 2>/dev/null && echo "state $f (recipe ENV hook)"; done
for f in "$HOME"/Library/LaunchAgents/*paperboat* /Library/LaunchAgents/*paperboat* /Library/LaunchDaemons/*paperboat*; do [ -e "$f" ] && echo "unit $f"; done
for p in $( (pgrep -x pb; pgrep '^paperboat') 2>/dev/null); do echo "process $p $(ps -o comm= -p $p)"; done
true
'''

    # The Paperboat root stays trusted in the System keychain after pb's files are gone (LEFTOVERS and PURGE never look
    # there), so the next install shows no certificate dialog. Only our root, by its name, as pb's own trust check reads it.
    UNTRUST = r'''
for h in $(sudo -n security find-certificate -a -Z -c "Paperboat Local Root CA" /Library/Keychains/System.keychain 2>/dev/null \
    | awk '/^SHA-1 hash:/ {print $3}'); do sudo -n security delete-certificate -Z "$h" /Library/Keychains/System.keychain; done
true
'''

    PURGE = r'''
uid=$(id -u)
for f in "$HOME"/Library/LaunchAgents/*paperboat* /Library/LaunchAgents/*paperboat*; do [ -e "$f" ] && { launchctl bootout "gui/$uid" "$f"; sudo -n rm -f "$f"; }; done
for f in /Library/LaunchDaemons/*paperboat*; do [ -e "$f" ] && { sudo -n launchctl bootout system "$f"; sudo -n rm -f "$f"; }; done
sudo -n pkill -x pb; sudo -n pkill '^paperboat'
rm -f "$HOME/.local/bin/pb"; sudo -n rm -f /usr/local/bin/pb /opt/homebrew/bin/pb
sudo -n rm -rf "$HOME/Library/Application Support/Paperboat" "/Library/Application Support/Paperboat" /Library/PrivilegedHelperTools/Paperboat /Library/PrivilegedHelperTools/io.paperboat.machineguard /Library/PrivilegedHelperTools/com.pinksaucepasta.paperboat* /var/lib/paperboat "$HOME/.config/paperboat" /etc/paperboat
rm -f "$HOME"/.pb-e2e-token-* /tmp/pb-new-*
true
'''
