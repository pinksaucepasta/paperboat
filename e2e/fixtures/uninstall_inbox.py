"""What `pb uninstall` has to do with the Paperboat Inbox (product rule of 2026-12-01; pb's own words: "The Paperboat
Inbox is kept if it holds files you received").

The Inbox is ~/Downloads/Paperboat, on a Mac ~/Paperboat/Inbox (FOLDERS). It, and a Mac's ~/Paperboat with it, is removed
when it holds no user file. When it holds any, each is kept byte
for byte and uninstall says where: "Kept your Paperboat Inbox at <path>: it holds files you received." or `inbox_kept`
in its JSON. A copy from before and one from after are compared.

What is NOT a user file (coordinator, 2026-12-01): empty folders, the operating system's own clutter (CLUTTER), and
Paperboat's own files in the Inbox folder itself (MARKERS). An Inbox with nothing else has to be removed. Everything
else is a user file, other dot files and links included; a link is never followed and has to stay as it was.

A snapshot is {folder: {path under it ('' for the folder itself): (kind, size, what is compared)}}: a file's sha256, a
link's target. Those are only compared; what is kept as evidence is names and sizes."""
import base64
import json
import re
import shlex

from e2e.core import verdict as V

READ_TO_THE_END = 'PBE2E-INBOX-READ'
CLUTTER = ('.DS_Store', '.localized', 'Icon\r')  # and every AppleDouble `._name`
WINDOWS_CLUTTER = ('desktop.ini', 'thumbs.db')   # whatever the case
# the names the product writes into the Inbox folder itself (cli/internal/inbox), each matched in full
MARKERS = tuple(map(re.compile, (
    r'\.paperboat-receipts\.json',                 # inbox.go:33 journalName
    r'\.paperboat-receipts\.lock',                 # inbox.go:34 journalLockName
    r'\.paperboat-receipts\.json\.rejected-[0-9]+',  # inbox.go:681, an unreadable journal put aside
    r'\.paperboat-links\.(?:json|lock)',            # paths.go linksName, linksLockName
    r'\.paperboat-senders\.json',                  # senders.go sendersName
    r'\.paperboat-ids\.key',                       # file_id.go idKeyName
    r'\.paperboat-delivery-[0-9a-f]{16}',          # deliver.go:33-37, 8 random bytes in hex
    # inbox.go partial transfer, around a minted transfer id only (protocol.ValidFileTransferID): hostd's
    # transfer_<uuid v4, lowercase> or pb send's self_<16 hex>
    r'\.paperboat-transfer-(?:transfer_[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}|self_[0-9a-f]{16})\.part',
    r'\.paperboat-inbox-probe-[0-9]+',             # inbox.go:578, os.CreateTemp puts a number for the *
    # what a crash can leave of a write of the journal (atomicfile/temporary_name.go:12-20 at 4fb1d94397); both
    # forms on every system, as there
    r'\.\.paperboat-(?:receipts\.json|links\.json|senders\.json|ids\.key)[0-9]+',  # Unix
    r'\.paperboat-[0-9a-f]{32}',                    # Windows
)))
# what is read of a home -> the Inbox in it ('' for the folder itself), by the folder's last two names
FOLDERS = {'Downloads/Paperboat': '', 'Paperboat': 'Inbox'}
SAID = re.compile(r'Kept your Paperboat Inbox at (.+?): it holds files you received')
SAID_JSON = re.compile(r'"inbox_kept"\s*:\s*(\[[^\]]*\]|"(?:[^"\\]|\\.)*")')

# HOMES: shell words naming the home directories to look in. find follows no link, and hands every name over as it is;
# names and link targets travel in base64 (a name may end in a carriage return). Any failure exits non-zero.
_POSIX_READ = r"""for h in HOMES; do for d in "$h/Downloads/Paperboat" "$h/Paperboat"; do [ -e "$d" ] || [ -L "$d" ] || continue
printf 'R\t%s\n' "$(printf %s "$d" | base64 | tr -d '\n')"
find "$d" -exec sh -c '
digest() { if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi; }
for p do
  size=0; seen=-
  if [ -L "$p" ]; then kind=link; target=$(readlink "$p") || exit 3; seen=$(printf %s "$target" | base64 | tr -d "\n")
  elif [ -d "$p" ]; then kind=dir
  elif [ -f "$p" ]; then kind=file; size=$(wc -c < "$p") || exit 3; seen=$(digest < "$p") || exit 3; seen=${seen%% *}
  else kind=other; fi
  printf "%s\t%s\t%s\t%s\n" $kind $((size)) "$seen" "$(printf %s "$p" | base64 | tr -d "\n")"
done' sh {} + || exit 3
done; done
echo PBE2E-INBOX-READ"""


def posix_read(homes):
    return _POSIX_READ.replace('HOMES', homes)


# Get-ChildItem -Recurse of Windows PowerShell walks into junctions, so the folders are walked here: no link is entered
WINDOWS_READ = r"""$ErrorActionPreference = 'Stop'
function Text64($text) { [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes([string]$text)) }
function Show($item) {
  $name = Text64 $item.FullName
  if ($item.Attributes -band [IO.FileAttributes]::ReparsePoint) {
    "link`t0`t$(Text64 ($item.LinkType + '>' + (@($item.Target) -join '|')))`t$name"
  } elseif ($item.PSIsContainer) {
    "dir`t0`t-`t$name"
    foreach ($child in @(Get-ChildItem -Force -LiteralPath $item.FullName)) { Show $child }
  } else {
    "file`t$($item.Length)`t$((Get-FileHash -Algorithm SHA256 -LiteralPath $item.FullName).Hash.ToLower())`t$name"
  }
}
foreach ($folder in (Join-Path $env:USERPROFILE 'Downloads\Paperboat'), (Join-Path $env:USERPROFILE 'Paperboat')) {
  if (Test-Path -LiteralPath $folder) {
    $root = Get-Item -Force -LiteralPath $folder
    "R`t$(Text64 $root.FullName)"
    Show $root
  }
}
'PBE2E-INBOX-READ'
"""


def _decoded(value):
    return base64.b64decode(value, validate=True).decode('utf-8', 'surrogateescape')


def parse(output):
    lines = [line.rstrip('\r') for line in output.split('\n') if line.strip()]
    if not lines or lines[-1] != READ_TO_THE_END:
        raise V.SetupError(f'the Inbox listing did not finish: {output[-400:]!r}')
    snapshot, root = {}, None
    for line in lines[:-1]:
        fields = line.split('\t')
        try:
            if fields[0] == 'R' and len(fields) == 2:
                root = _decoded(fields[1])
                snapshot[root] = {}
                continue
            kind, size, seen, path = fields
            path = _decoded(path)
            if kind not in ('file', 'dir', 'link', 'other') or not root or not path.startswith(root):
                raise ValueError
            snapshot[root][path[len(root):].replace('\\', '/').lstrip('/')] = (kind, int(size), seen)
        except ValueError:
            raise V.SetupError(f'the Inbox listing has a line that cannot be read: {line[:300]!r}') from None
    return snapshot


def _read(device, script):
    done = device.sh(script, timeout=180)
    if done.code:
        raise V.SetupError(f'cannot read the Inbox on {device.label}: {str(done.output)[-500:]}')
    return parse(done.stdout)


def read(device, home=None):
    """The Inbox folders of the device's user; of the user whose home is `home`, read as root; in a container, of every
    user it has."""
    if home is not None:
        return _read(device, f'sudo -n sh -c {shlex.quote(posix_read(shlex.quote(home)))}')
    if device.is_windows:
        return _read(device, WINDOWS_READ)
    if device.os != 'container':
        return _read(device, posix_read('"$HOME"'))
    with device.as_user(None):
        found = _read(device, posix_read('"$HOME" $(cut -d: -f6 /etc/passwd | sort -u)'))
    for user in sorted(user for user in device.pb_installs if user is not None):
        with device.as_user(user):  # a user given with --user may have no passwd entry
            found.update(_read(device, posix_read('"$HOME"')))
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


def is_clutter(leaf):
    return leaf in CLUTTER or leaf.startswith('._') or leaf.casefold() in WINDOWS_CLUTTER


def inbox_in(root):
    """'' when `root` is the Inbox itself, else the name of the Inbox in it."""
    root = _same(root)
    return FOLDERS['Downloads/Paperboat' if root.endswith(('/Downloads/Paperboat', '/downloads/paperboat')) else 'Paperboat']


def in_inbox(root, name):
    """`name` under `root` as a path in the Inbox, None when it is beside it."""
    inbox = inbox_in(root)
    if not inbox:
        return name
    return '' if name == inbox else name[len(inbox) + 1:] if name.startswith(inbox + '/') else None


def is_user_file(root, name, entry):
    """Whether this entry, `name` under `root`, is something of the user's that pb uninstall has to keep."""
    inside, kind = in_inbox(root, name), entry[0]
    if not inside or kind == 'dir':  # a folder with nothing of the user's in it counts as empty
        return False
    if kind != 'file':  # a link, whatever it is called
        return True
    parts = inside.split('/')
    return not (is_clutter(parts[-1]) or len(parts) == 1 and any(marker.fullmatch(parts[0]) for marker in MARKERS))


def inbox_of(root):
    return f'{root}/{inbox_in(root)}'.rstrip('/')


def user_files(snapshot):
    return [f'{root}/{name}' for root, entries in snapshot.items()
            for name, entry in entries.items() if is_user_file(root, name, entry)]


def judge(before, after, said):
    """-> what pb uninstall did wrong."""
    problems = []
    said = {_same(path): path for path in said}
    for root in sorted({*before, *after}):
        was, now = before.get(root, {}), after.get(root, {})
        told = said.pop(_same(inbox_of(root)), None) is not None
        beside = sorted(name for name, entry in now.items()
                        if name and in_inbox(root, name) is None
                        and not (entry[0] == 'file' and is_clutter(name.rsplit('/', 1)[-1])))
        if beside:
            problems.append(f'left in {root} beside the Inbox: {beside}')
        mine = {name: entry for name, entry in was.items() if is_user_file(root, name, entry)}
        if mine:
            for name, entry in sorted(mine.items()):
                what = f'{root}/{_shown(name)} ({entry[0]}, {entry[1]} bytes)'
                if name not in now:
                    problems.append(f'a user file in the Inbox is gone after pb uninstall: {what}')
                elif now[name] != entry:
                    problems.append(f'a user file in the Inbox changed in pb uninstall: {what}, now {now[name][0]}, '
                                    f'{now[name][1]} bytes')
            if not told:
                problems.append(f'{inbox_of(root)} held {len(mine)} user file(s) and pb uninstall did not say it kept it')
            continue
        if told:
            problems.append(f'pb uninstall says it kept {inbox_of(root)}, which held no user file')
        if now:
            left = [_shown(f'{root}/{name}' if name else root) for name in sorted(now)]
            problems.append(f'left behind although the Inbox held no user file: {left}')
    problems += [f'pb uninstall says it kept {path}, where the harness found no Inbox' for path in sorted(said.values())]
    return problems


def allow_user_data(problems, after):
    """Windows: the user's Inbox is the user's own data (like Taildrop), kept or not, with files or without,
    told or not: it is no leftover. -> (the problems that remain, the `ignored user data: <path>` lines). A user file
    that is gone or changed after pb uninstall stays a problem (those never match here), and so does anything else left
    in the folder beside the Inbox."""
    allowed = ('left behind although the Inbox held no user file',)
    allowed_text = ('which held no user file', 'user file(s) and pb uninstall did not say it kept it')
    remaining, dropped = [], False
    for problem in problems:
        if problem.startswith(allowed) or problem.endswith(allowed_text):
            dropped = True
        else:
            remaining.append(problem)
    lines = []
    if dropped:
        for root, entries in sorted(after.items()):
            if inbox_in(root) in entries:
                lines.append(f'ignored user data: {inbox_of(root)}')
        lines += [f'ignored user data: {path}' for path in user_files(after)]
    return remaining, lines


def _shown(name):
    return name.replace('\r', '\\r').replace('\n', '\\n').replace('\t', '\\t')


def listing(snapshot):
    lines = [f'{kind:5} {size:>12} {_shown(f"{root}/{name}")}'.rstrip('/') for root, entries in sorted(snapshot.items())
             for name, (kind, size, _) in sorted(entries.items())]
    return '\n'.join(lines[:500]) or 'no Paperboat folder'


def report(before, after, said):
    """The evidence: names and sizes, and what uninstall said it kept."""
    return (f'before pb uninstall:\n{listing(before)}\n\nafter pb uninstall:\n{listing(after)}\n\n'
            f'pb uninstall said it kept: {sorted(said) or "nothing"}\n')
