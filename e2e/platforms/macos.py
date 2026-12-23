"""A real Mac over ssh (a macpool runner: every login runs in the GUI session, so launchd and the keychain work).
Same POSIX helpers as Linux; launchd instead of systemd."""
import shlex
import time

from e2e.core import config
from e2e.core import verdict as V
from e2e.platforms import pblogs
from e2e.platforms.base import LIMIT
from e2e.platforms.linux import LinuxDevice

# The machine guard's own names (cli/internal/machineguard: darwinAnchor, DefaultStateDir, TemporaryPACURL), spelled
# out in LEFTOVERS/PURGE above; rows that read the same state import them from here.
GUARD_ANCHOR = 'com.apple/000.paperboat-machineguard'
GUARD_STATE_DIR = '/Library/Application Support/Paperboat/machineguard'
OWN_PAC_URL = 'http://127.0.0.1:17391/proxy.pac'


class MacDevice(LinuxDevice):
    os = 'macos'
    BINARIES = {'Darwin arm64': 'pb-darwin-arm64'}
    PREP = 'export PATH="/usr/local/bin:/opt/homebrew/bin:$PATH"; '  # sshd's own PATH has no /usr/local/bin
    AGENT = config.mac_names().DAEMON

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
  for label in $(sudo -n launchctl print "$d" 2>/dev/null | grep -oE 'paperboat(d|\.[A-Za-z0-9._-]+)' | sort -u); do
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
                                 'eventMessage CONTAINS[c] "paperboat"\' 2>&1 | tail -n 200; true')

    def _not_started(self, services):
        loaded = {self._job(entry)[1] for entry in self._services()}
        return [entry for entry in services if self._job(entry)[1] not in loaded]

    def uninstall(self):
        # As on Linux, but the install is two paths here (cli/internal/hostruntime/service: the real binary under
        # /Library/Application Support/Paperboat/bin, linked from /usr/local/bin/pb): an unprivileged run over ssh
        # is refused with the exact `sudo -- ...` command pb prints, so run that for whichever path is there. This
        # serves the cleanup check, a row's own uninstall step (G-26) and ensure_clean; nothing-left is unchanged.
        return self.sh('if [ -x /usr/local/bin/pb ]; then sudo -n -- /usr/local/bin/pb uninstall --confirmation "UNINSTALL PAPERBOAT" '
                       '--hostname "$(hostname)" --json; '
                       'elif [ -x "/Library/Application Support/Paperboat/bin/pb" ]; then '
                       'sudo -n -- "/Library/Application Support/Paperboat/bin/pb" uninstall --confirmation "UNINSTALL PAPERBOAT" '
                       '--hostname "$(hostname)" --json; fi', timeout=600)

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
            'service': 'pb daemon status --json 2>&1; launchctl list | grep -i paperboat; sudo -n launchctl list | grep -i paperboat; true',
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
for p in /usr/local/bin/pb "/Library/Application Support/Paperboat/bin/pb"; do { [ -e "$p" ] || [ -L "$p" ]; } && echo "binary $p"; done
for d in "$HOME/Library/Application Support/Paperboat" "/Library/Application Support/Paperboat" "$HOME/.config/paperboat" /etc/paperboat /var/run/paperboat; do
  sudo -n test -e "$d" && echo "state $d"; done
for f in /etc/bashrc /etc/zshenv; do sudo -n grep -qi "paperboat-env-hook" "$f" 2>/dev/null && echo "state $f (recipe ENV hook)"; done
for f in "$HOME"/Library/LaunchAgents/*paperboat* /Library/LaunchAgents/*paperboat* /Library/LaunchDaemons/*paperboat*; do [ -e "$f" ] && echo "unit $f"; done
for p in $( (pgrep -x pb; pgrep '^paperboat') 2>/dev/null); do echo "process $p $(ps -o comm= -p $p)"; done
# What the machine guard leaves on lo0, in PF and in the System keychain survives pb's files: a leftover Paperboat
# alias (127.100.0.0/16, the browser gateway included, or a managed-SSH source slot 127.0.<0-63>.200), a rule in
# the guard's PF anchor, a Paperboat root or the guard's own PAC still enabled as the system auto-proxy is left
# behind by any cell's pb uninstall, not only G-26's.
IFCONFIG=$(command -v ifconfig || echo /sbin/ifconfig)
PFCTL=$(command -v pfctl || echo /sbin/pfctl)
NETWORKSETUP=$(command -v networksetup || echo /usr/sbin/networksetup)
sudo -n "$IFCONFIG" lo0 2>/dev/null | awk '$1=="inet" { split($2,a,"."); if ((a[1]==127 && a[2]==100) || (a[1]==127 && a[2]==0 && a[3]>=0 && a[3]<64 && a[4]==200)) print "alias-lo0 " $2 }'
sudo -n "$PFCTL" -a com.apple/000.paperboat-machineguard -s rules 2>/dev/null | awk 'NF { print "pf-anchor com.apple/000.paperboat-machineguard"; exit }'
for h in $(sudo -n security find-certificate -a -Z -c "Paperboat Local Root CA" /Library/Keychains/System.keychain 2>/dev/null | awk '/^SHA-1 hash:/ {print $3}'); do echo "keychain-root $h"; done
sudo -n "$NETWORKSETUP" -listallnetworkservices 2>/dev/null | while IFS= read -r s; do
  case "$s" in ""|"An asterisk"*|\**) continue;; esac
  "$NETWORKSETUP" -getautoproxyurl "$s" 2>/dev/null | awk -v svc="$s" '/^URL:/ {u=$2} /^Enabled:/ {e=$2} END { if (e=="Yes" && u=="http://127.0.0.1:17391/proxy.pac") print "system-proxy " svc }'
done
true
'''

    # The Paperboat root in the System keychain: LEFTOVERS flags it and PURGE removes it (below), so no cell leaves
    # it trusted for the next. G-27's setup uses this to take it away before an install on purpose. Only our root,
    # by its name, as pb's own trust check reads it.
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
sudo -n rm -f /usr/local/bin/pb
sudo -n rm -rf "$HOME/Library/Application Support/Paperboat" "/Library/Application Support/Paperboat" "$HOME/.config/paperboat" /etc/paperboat /var/run/paperboat
rm -f "$HOME"/.pb-e2e-token-* /tmp/pb-new-*
# The rest of what LEFTOVERS flags, so a runner goes back clean whatever pb left: Paperboat lo0 aliases, the guard
# PF anchor's rules, its keychain roots and its own PAC still enabled as the system auto-proxy.
IFCONFIG=$(command -v ifconfig || echo /sbin/ifconfig)
PFCTL=$(command -v pfctl || echo /sbin/pfctl)
NETWORKSETUP=$(command -v networksetup || echo /usr/sbin/networksetup)
sudo -n "$IFCONFIG" lo0 2>/dev/null | awk '$1=="inet" { split($2,a,"."); if ((a[1]==127 && a[2]==100) || (a[1]==127 && a[2]==0 && a[3]>=0 && a[3]<64 && a[4]==200)) print $2 }' | while read -r a; do sudo -n "$IFCONFIG" lo0 -alias "$a" 2>/dev/null; done
sudo -n "$PFCTL" -a com.apple/000.paperboat-machineguard -F all 2>/dev/null
for h in $(sudo -n security find-certificate -a -Z -c "Paperboat Local Root CA" /Library/Keychains/System.keychain 2>/dev/null | awk '/^SHA-1 hash:/ {print $3}'); do sudo -n security delete-certificate -Z "$h" /Library/Keychains/System.keychain 2>/dev/null; done
sudo -n "$NETWORKSETUP" -listallnetworkservices 2>/dev/null | while IFS= read -r s; do
  case "$s" in ""|"An asterisk"*|\**) continue;; esac
  sudo -n "$NETWORKSETUP" -getautoproxyurl "$s" 2>/dev/null | awk -v svc="$s" '/^URL:/ {u=$2} /^Enabled:/ {e=$2} END { if (e=="Yes" && u=="http://127.0.0.1:17391/proxy.pac") print svc }' | while read -r on; do sudo -n "$NETWORKSETUP" -setautoproxystate "$on" off; done
done
true
'''
