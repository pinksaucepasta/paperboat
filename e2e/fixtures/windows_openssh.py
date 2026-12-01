"""The one thing `pb uninstall` may leave on a Windows PATH (coordinator, 2026-12-01): Microsoft's OpenSSH, which the
person may go on using, stays installed with its one Machine PATH entry, and only when Paperboat installed it in this
very cell. Whatever cannot be proven is a leftover like any other.

Proven means all of:
- before the install neither the folder %ProgramFiles%\\OpenSSH nor the entry was there;
- the product's own record, read before `pb uninstall`, says it installed OpenSSH in this cell. That record is
  <ProgramData>\\Paperboat\\openssh-install.json, written only when pairing installed OpenSSH on a machine that had
  none (cli/internal/windowsopenssh/install_record.go, setup.go): schema 1, that folder, the approved version, and a
  moment inside this cell. A record that is there and says anything else proves nothing, whatever else there is. A
  build whose source writes it and left none did not install OpenSSH.
  Only for a build not known to write it: <ProgramData>\\Paperboat\\users\\<instance>\\ssh\\firewall-state.json has
  two snapshots of two different moments, both inside this cell: only an install writes that (provision.go: one
  before and one after its installer); a repair, or adopting an OpenSSH that was there, writes one moment twice
  (firewall.go RepairFirewallOwnership);
- what stays is that package: sshd.exe in that folder, the approved version, validly signed by the publisher
  (compatibility.json, checked as verifyBinary does).
The times compared are all the Windows machine's own."""
import base64
from datetime import datetime, timezone
import json
import re

from e2e.core import config, verdict as V
from e2e.fixtures import build

ENTRY = 'Machine|C:\\Program Files\\OpenSSH\\'  # exactly this, once
SCHEMA = 'paperboat.windows-openssh-firewall/v1'
RECORD_NAME = 'openssh-install.json'
COMPATIBILITY = 'cli/internal/windowsopenssh/compatibility.json'
READ_TO_THE_END = 'PBE2E-OPENSSH-READ'

_START = '''$ErrorActionPreference = 'Stop'
"now`t$([DateTime]::UtcNow.ToString('o'))"
'''
BEFORE = _START + '''"folder`t$(Test-Path -LiteralPath (Join-Path $env:ProgramFiles 'OpenSSH'))"
'PBE2E-OPENSSH-READ'
'''
RECORD = _START + '''$users = Join-Path $env:ProgramData 'Paperboat\\users'
if (Test-Path -LiteralPath $users) {
  foreach ($user in @(Get-ChildItem -LiteralPath $users -Directory -Force)) {
    $file = Join-Path $user.FullName 'ssh\\firewall-state.json'
    if (Test-Path -LiteralPath $file) { "firewall`t$([Convert]::ToBase64String([IO.File]::ReadAllBytes($file)))" }
  }
}
$own = Join-Path $env:ProgramData 'Paperboat\\openssh-install.json'
if (Test-Path -LiteralPath $own) { "installed`t$([Convert]::ToBase64String([IO.File]::ReadAllBytes($own)))" }
'PBE2E-OPENSSH-READ'
'''
PACKAGE = _START + '''$server = Join-Path $env:ProgramFiles 'OpenSSH\\sshd.exe'
if (Test-Path -LiteralPath $server) {
  Import-Module -Name (Join-Path ([Environment]::SystemDirectory) 'WindowsPowerShell\\v1.0\\Modules\\Microsoft.PowerShell.Security\\Microsoft.PowerShell.Security.psd1')
  "version`t$((Get-Item -LiteralPath $server).VersionInfo.FileVersion)"
  $signed = Get-AuthenticodeSignature -LiteralPath $server
  "signature`t$($signed.Status)`t$($signed.SignerCertificate.Subject)"
}
'PBE2E-OPENSSH-READ'
'''


def read(device, script):
    """-> the listed (name, value, ...) rows. Anything but a listing that finished is an error, never an empty one."""
    done = device.sh(script, timeout=120)
    lines = [line.rstrip('\r') for line in str(done.stdout).split('\n') if line.strip()]
    if done.code or not lines or lines[-1] != READ_TO_THE_END:
        raise V.SetupError(f'exit {done.code}: {str(done.output)[-300:]}')
    return [line.split('\t') for line in lines[:-1]]


def values(rows, name):
    return [row[1:] for row in rows if row[0] == name]


def moment(text):
    """An RFC 3339 time of Go or .NET, whose fractions have up to nine digits."""
    found = re.fullmatch(r'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(?:\.(\d+))?(Z|[+-]\d\d:\d\d)', str(text))
    if not found:
        raise ValueError(f'not a time: {str(text)[:40]!r}')
    whole, fraction, zone = found.groups()
    return datetime.fromisoformat(f'{whole}.{(fraction or "0")[:6].ljust(6, "0")}'
                                  f'{"+00:00" if zone == "Z" else zone}').astimezone(timezone.utc)


def folder_of(entry):
    return entry.partition('|')[2].rstrip('\\').casefold()


def writes_record(commit):
    """Whether the source of the build under test writes openssh-install.json."""
    build.git('cat-file', '-e', f'{commit}^{{commit}}')
    found = build.git('grep', '--quiet', '--fixed-strings', f'"{RECORD_NAME}"', commit, '--',
                      'cli/internal/windowsopenssh', ':(exclude,glob)**/*_test.go', check=False).returncode
    if found not in (0, 1):
        raise V.SetupError(f'cannot tell whether {commit[:12]} writes {RECORD_NAME}: git grep exited {found}')
    return found == 0


def recorded_here(raw, began, until, version):
    """None when openssh-install.json says this OpenSSH was installed between `began` and `until`, else why not."""
    record = json.loads(raw.decode('utf-8'))
    if type(record.get('schema')) is not int or record['schema'] != 1:
        return f'{RECORD_NAME} has the schema {str(record.get("schema"))[:80]!r}'
    if str(record['install_root']).rstrip('\\').casefold() != folder_of(ENTRY):
        return f'{RECORD_NAME} names another folder: {str(record["install_root"])[:120]!r}'
    if record['version'] != version:
        return f'{RECORD_NAME} names version {str(record["version"])[:40]!r}, not {version}'
    at = moment(record['installed_at'])
    if not began <= at <= until:
        return (f'{RECORD_NAME} is of {at.isoformat()}, not of this cell ({began.isoformat()} to '
                f'{until.isoformat()})')
    return None


def installed_here(raw, began, until):
    """None when this record says an install ran between `began` and `until`, else why it does not."""
    record = json.loads(raw.decode('utf-8-sig'))
    if record.get('schema') != SCHEMA:
        return f'the record has the schema {str(record.get("schema"))[:80]!r}'
    first, second = moment(record['before']['captured_at']), moment(record['after']['captured_at'])
    if first == second:
        return 'the record has one moment twice: it was written by a repair or for an OpenSSH that was there'
    if not began <= first < second <= until:
        return (f'the record is of {first.isoformat()} to {second.isoformat()}, not of this cell '
                f'({began.isoformat()} to {until.isoformat()})')
    return None


class Proof:
    """One cell's: before_install() before anything is installed, read_record() before `pb uninstall`, then allow()
    over the PATH entries that are still there after it. writes_record: the build under test is known to write
    openssh-install.json."""

    def __init__(self, t, device, writes_record=False):
        self.t, self.device, self.writes_record = t, device, writes_record
        self.began, self.was_there = None, 'nothing was read before the install'
        self.records, self.unread = None, 'the install record was not read before pb uninstall'

    def before_install(self, path_before):
        rows = read(self.device, BEFORE)
        self.began = moment(values(rows, 'now')[0][0])
        there = []
        if values(rows, 'folder') != [['False']]:
            there.append('the folder %ProgramFiles%\\OpenSSH')
        if any(folder_of(entry) == folder_of(ENTRY) for entry in path_before):
            there.append('its PATH entry')
        self.was_there = f'before the install the machine already had {" and ".join(there)}' if there else None

    def read_record(self):
        """Never raises: what cannot be read proves nothing."""
        try:
            rows = read(self.device, RECORD)
            until = moment(values(rows, 'now')[0][0])
            firewall = [base64.b64decode(row[0], validate=True) for row in values(rows, 'firewall')]
            own = [base64.b64decode(row[0], validate=True) for row in values(rows, 'installed')]
            self.records = (until, own[0] if own else None, firewall)
            self.unread = None
        except Exception as problem:
            self.unread = f'the install record could not be read: {type(problem).__name__}: {problem}'[:400]

    def refusal(self):
        """-> (why the entry may not stay, or None; the version that stays; what proves Paperboat installed it)."""
        try:
            if self.was_there or self.unread:
                return self.was_there or self.unread, None, None
            approved = json.loads((config.REPO / COMPATIBILITY).read_text())
            why, proof = self.who_installed(approved['approved_version'])
            if why:
                return why, None, None
            rows = read(self.device, PACKAGE)
            version = values(rows, 'version')
            signature = values(rows, 'signature')
            if not version:
                why = 'there is no sshd.exe in %ProgramFiles%\\OpenSSH: the entry does not lead to the package'
            elif not version[0][0].startswith(approved['approved_version']):
                why = f'sshd.exe is version {version[0][0][:40]!r}, not {approved["approved_version"]}'
            elif not signature or signature[0][0] != 'Valid' \
                    or approved['expected_publisher'].casefold() not in signature[0][-1].casefold():
                why = f'sshd.exe is not validly signed by {approved["expected_publisher"]}: {signature}'[:300]
            return (why, None, None) if why else (None, version[0][0], proof)
        except Exception as problem:
            return f'it could not be checked: {type(problem).__name__}: {problem}'[:400], None, None

    def who_installed(self, approved):
        """-> (why nothing says Paperboat installed it in this cell, or None; what says it)."""
        until, own, firewall = self.records
        unreadable = lambda name, problem: f'{name} could not be read: {type(problem).__name__}: {problem}'[:300]
        errors = (ValueError, KeyError, TypeError, AttributeError)
        if own is not None:  # the product's own word: nothing else is asked
            try:
                return recorded_here(own, self.began, until, approved), RECORD_NAME
            except errors as problem:
                return unreadable(RECORD_NAME, problem), None
        if self.writes_record:
            return (f'this build writes {RECORD_NAME} when it installs OpenSSH, and there was none before pb '
                    'uninstall'), None
        if not firewall:
            return f'the machine had no install record ({RECORD_NAME} or firewall-state.json) before pb uninstall', None
        reasons = []
        for raw in firewall:
            try:
                reasons.append(installed_here(raw, self.began, until))
            except errors as problem:
                reasons.append(unreadable('firewall-state.json', problem))
        if None not in reasons:
            return '; '.join(reasons), None
        return None, f'firewall-state.json of its install; this build is not known to write {RECORD_NAME}'

    def allow(self, added):
        """`added`: the PATH entries the install added that are still there. -> those that are leftovers."""
        if ENTRY not in added:
            return [f'PATH entry {entry}' for entry in added]
        why, version, proof = self.refusal()
        left = list(added)
        if why is None:
            left.remove(ENTRY)  # once: a second copy of it is a leftover
            self.t.note('allowed_leftover', f'Microsoft OpenSSH {version} and its PATH entry {ENTRY} stay after pb '
                                            f'uninstall: Paperboat installed them in this cell ({proof}; neither was '
                                            'there before)')
        return [f'PATH entry {entry}' + (f' (not allowed to stay: {why})' if why and entry == ENTRY else '')
                for entry in left]
