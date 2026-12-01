"""What `pb uninstall` has to do with the Paperboat Inbox (product rule of 2026-12-01; pb's own words: "The Paperboat
Inbox is kept if it holds files you received").

~/Paperboat/Inbox, and ~/Paperboat with it, is removed when it holds no user file. When it holds any, each is kept byte
for byte and uninstall says where: "Kept your Paperboat Inbox at <path>: it holds files you received." or `inbox_kept`
in its JSON. A copy from before and one from after are compared.

A user file here is a file with an ordinary name somewhere under Inbox. Nothing the product says tells whether hidden or
system files (.DS_Store, desktop.ini, Thumbs.db), empty folders or links count: an Inbox that held only such things is
not judged either way.

A snapshot is {folder: {path under it ('' for the folder itself): (kind, size, sha256)}}. The hashes are only compared;
what is kept as evidence is names and sizes."""
import json
import re
import shlex

from e2e.core import verdict as V

READ_TO_THE_END = 'PBE2E-INBOX-READ'
SYSTEM_NAMES = ('desktop.ini', 'thumbs.db')
SAID = re.compile(r'Kept your Paperboat Inbox at (.+?): it holds files you received')
SAID_JSON = re.compile(r'"inbox_kept"\s*:\s*(\[[^\]]*\]|"(?:[^"\\]|\\.)*")')

# {homes}: shell words naming the home directories to look in. A failure to list or read exits non-zero.
POSIX_READ = r'''for h in {homes}; do d="$h/Paperboat"; [ -e "$d" ] || [ -L "$d" ] || continue
printf 'R\t%s\n' "$d"; list=$(find "$d") || exit 3
printf '%s\n' "$list" | while IFS= read -r p; do
  size=0; sum=-
  if [ -L "$p" ]; then kind=link; elif [ -d "$p" ]; then kind=dir; elif [ -f "$p" ]; then kind=file; else kind=other; fi
  if [ $kind = file ]; then
    size=$(wc -c < "$p") || exit 3
    if command -v sha256sum >/dev/null 2>&1; then sum=$(sha256sum < "$p") || exit 3; else sum=$(shasum -a 256 < "$p") || exit 3; fi
  fi
  printf '%s\t%s\t%s\t%s\n' $kind $((size)) "${{sum%% *}}" "$p"
done || exit 3
done
echo PBE2E-INBOX-READ'''

WINDOWS_READ = r'''$ErrorActionPreference = 'Stop'
$folder = Join-Path $env:USERPROFILE 'Paperboat'
if (Test-Path -LiteralPath $folder) {
  $root = Get-Item -Force -LiteralPath $folder
  "R`t$($root.FullName)"
  foreach ($item in @($root) + @(Get-ChildItem -Force -Recurse -LiteralPath $root.FullName)) {
    if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) { "link`t0`t-`t$($item.FullName)" }
    elseif ($item.PSIsContainer) { "dir`t0`t-`t$($item.FullName)" }
    else { "file`t$($item.Length)`t$((Get-FileHash -Algorithm SHA256 -LiteralPath $item.FullName).Hash.ToLower())`t$($item.FullName)" }
  }
}
'PBE2E-INBOX-READ'
'''


def parse(output):
    lines = [line.rstrip('\r') for line in output.split('\n') if line.strip()]
    if not lines or lines[-1] != READ_TO_THE_END:
        raise V.SetupError(f'the Inbox listing did not finish: {output[-400:]!r}')
    snapshot, root = {}, None
    for line in lines[:-1]:
        fields = line.split('\t', 3)
        if fields[0] == 'R' and len(fields) == 2:
            root = fields[1]
            snapshot[root] = {}
        elif root and len(fields) == 4 and fields[0] in ('file', 'dir', 'link', 'other') \
                and fields[3].startswith(root):
            name = fields[3][len(root):].replace('\\', '/').lstrip('/')
            snapshot[root][name] = (fields[0], int(fields[1]), fields[2])
        else:
            raise V.SetupError(f'the Inbox listing has a line that cannot be read: {line[:300]!r}')
    return snapshot


def _read(device, script):
    done = device.sh(script, timeout=180)
    if done.code:
        raise V.SetupError(f'cannot read the Inbox on {device.label}: {str(done.output)[-500:]}')
    return parse(done.stdout)


def read(device, home=None):
    """~/Paperboat of the device's user; of the user whose home is `home`, read as root; in a container, of every
    user it has."""
    if home is not None:
        return _read(device, f'sudo -n sh -c {shlex.quote(POSIX_READ.format(homes=shlex.quote(home)))}')
    if device.is_windows:
        return _read(device, WINDOWS_READ)
    if device.os != 'container':
        return _read(device, POSIX_READ.format(homes='"$HOME"'))
    with device.as_user(None):
        found = _read(device, POSIX_READ.format(homes='"$HOME" $(cut -d: -f6 /etc/passwd | sort -u)'))
    for user in sorted(user for user in device.pb_installs if user is not None):
        with device.as_user(user):  # a user given with --user may have no passwd entry
            found.update(_read(device, POSIX_READ.format(homes='"$HOME"')))
    return found


def said_kept(texts):
    """Every path uninstall's output says it kept: its sentence, or `inbox_kept` in its JSON."""
    paths = set()
    for text in texts:
        paths.update(SAID.findall(text or ''))
        for value in SAID_JSON.findall(text or ''):
            try:
                value = json.loads(value)
            except ValueError:
                continue
            paths.update(item for item in (value if isinstance(value, list) else [value]) if isinstance(item, str))
    return paths


def _same(path):
    path = path.replace('\\', '/').rstrip('/')
    return path.casefold() if re.match(r'[A-Za-z]:', path) else path


def is_user_file(name, entry):
    parts = name.split('/')
    return entry[0] == 'file' and len(parts) > 1 and parts[0] == 'Inbox' \
        and not any(part.startswith('.') or part.casefold() in SYSTEM_NAMES for part in parts[1:])


def user_files(snapshot):
    return [f'{root}/{name}' for root, entries in snapshot.items()
            for name, entry in entries.items() if is_user_file(name, entry)]


def judge(before, after, said):
    """-> (what pb uninstall did wrong, what the rule does not say and so is not judged)."""
    problems, unclear = [], []
    said = {_same(path): path for path in said}
    for root in sorted({*before, *after}):
        was, now = before.get(root, {}), after.get(root, {})
        told = said.pop(_same(f'{root}/Inbox'), None) is not None
        beside = sorted(name for name in now if name and name != 'Inbox' and not name.startswith('Inbox/'))
        if beside:
            problems.append(f'left in {root} beside the Inbox: {beside}')
        mine = {name: entry for name, entry in was.items() if is_user_file(name, entry)}
        if mine:
            for name, entry in sorted(mine.items()):
                if name not in now:
                    problems.append(f'a file in the Inbox is gone after pb uninstall: {root}/{name} ({entry[1]} bytes)')
                elif now[name] != entry:
                    problems.append(f'a file in the Inbox changed in pb uninstall: {root}/{name} ({entry[1]} bytes '
                                    f'before, {now[name][1]} after)')
            if not told:
                problems.append(f'{root}/Inbox held {len(mine)} user file(s) and pb uninstall did not say it kept it')
            continue
        other = sorted(name for name in was if name.startswith('Inbox/'))
        if other:
            unclear.append(f'{root} held no ordinary file, only {other}')
            continue
        if told:
            problems.append(f'pb uninstall says it kept {root}/Inbox, which held no user file')
        if now and ('Inbox' in now or not beside):
            left = [f'{root}/{name}' if name else root for name in sorted(now)]
            problems.append(f'left behind although the Inbox held no user file: {left}')
    problems += [f'pb uninstall says it kept {path}, where the harness found no Inbox' for path in sorted(said.values())]
    return problems, unclear


def listing(snapshot):
    lines = [f'{kind:5} {size:>12} {root}/{name}'.rstrip('/') for root, entries in sorted(snapshot.items())
             for name, (kind, size, _) in sorted(entries.items())]
    return '\n'.join(lines[:500]) or 'no Paperboat folder'


def report(before, after, said):
    """The evidence: names and sizes, and what uninstall said it kept."""
    return (f'before pb uninstall:\n{listing(before)}\n\nafter pb uninstall:\n{listing(after)}\n\n'
            f'pb uninstall said it kept: {sorted(said) or "nothing"}\n')


def unclear_reason(unclear):
    return ('not judged: the rule keeps the Inbox when it holds files the user received and does not say whether '
            'hidden or system files, empty folders or links count. ' + '; '.join(unclear))
