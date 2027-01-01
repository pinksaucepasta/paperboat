"""G-54 helpers: the CLI's own command catalog against the published manual pages (cli/internal/manpages/man/man1), and the judgement of a refusal.

Pure functions; the row runs pb on a machine and hands their output here."""
import io
import json
import re
import subprocess
import tarfile
import tempfile
from pathlib import Path

from e2e.core import config, verdict as V

RAW_GO = re.compile(r'dial tcp|context deadline exceeded|unexpected EOF|%!|panic:|goroutine \d|i/o timeout|connection refused|'
                    r'no such host|net/http|runtime error|nil pointer|\bEOF\b|json: |invalid character')
BARE_500 = re.compile(r'(?i)internal server error|\b(?:http|status(?: code)?|error|code)\W{0,3}5\d\d\b|\bHTTP/\d')
HIDDEN_FLAGS = {'help', 'version'}  # cobra adds them when a command runs; the reference lists help, the JSON help omits it
FLAG_LINE = re.compile(r'^(?:\\fB-\w\\fP, )?\\fB--([\w-]+)\\fP', re.M)
GLOBAL_FLAGS = re.compile(r'^Global options \(([^)]*)\)', re.M)
NEXT_STEP = re.compile(r'`pb [^`]+`|\bRun pb\b|\btry\b|\bretry\b|\bcheck\b|\buse\b|\bwait\b|\bsign in\b|\bask\b', re.I)


def docs_pages(directory):
    """{'pb exec': {'cwd', 'env', ...}} from the manual pages: the flags of OPTIONS and the global ones DESCRIPTION names."""
    pages = {}
    for path in sorted(directory.glob('pb*.1')):
        text = path.read_text()
        synopsis = re.search(r'^\.SH SYNOPSIS\n\\fB(pb(?: [a-z][\w-]*)*)', text, re.M)
        words = synopsis[1].split() if synopsis else []
        # the file name says where the command ends: an argument can be a plain word too
        title = next((' '.join(words[:n]) for n in range(len(words), 0, -1) if '-'.join(words[:n]) == path.stem), None)
        if not title:
            continue
        options = re.search(r'^\.SH OPTIONS\n(.*?)(?=^\.SH |\Z)', text, re.S | re.M)
        flags = set(FLAG_LINE.findall(options[1])) if options else set()
        inherited = GLOBAL_FLAGS.search(text)
        flags |= set(re.findall(r'--([\w-]+)', inherited[1])) if inherited else set()
        pages[title] = flags - HIDDEN_FLAGS
    return pages


def reference_pages(commit, repo=None):
    """docs_pages of cli/internal/manpages/man/man1 AT `commit` (the commit the pb under test was built from), read with git archive: the
    checkout the harness runs from may hold other pages. Only regular pb*.1 files are taken, by basename."""
    done = subprocess.run(['git', '-C', str(repo or config.REPO), 'archive', commit, 'cli/internal/manpages/man/man1'], capture_output=True,
                          timeout=120, check=False, stdin=subprocess.DEVNULL)
    if done.returncode:
        raise V.SetupError(f'cannot read cli/internal/manpages/man/man1 at the build commit {commit[:12]}: {done.stderr[-300:]!r}')
    with tempfile.TemporaryDirectory() as folder, tarfile.open(fileobj=io.BytesIO(done.stdout)) as archive:
        for member in archive:
            name = Path(member.name).name
            if member.isfile() and re.fullmatch(r'pb[\w-]*\.1', name):
                (Path(folder) / name).write_bytes(archive.extractfile(member).read())
        pages = docs_pages(Path(folder))
    if not pages:
        raise V.SetupError(f'commit {commit[:12]} has no reference pages under cli/internal/manpages/man/man1')
    return pages


def with_json(args, json_mode):
    """args with --json added BEFORE a `--` (after it, `--json` is the remote command's own argument and pb ignores it)."""
    args = list(args)
    if not json_mode:
        return args
    return args[:args.index('--')] + ['--json'] + args[args.index('--'):] if '--' in args else args + ['--json']


def catalog(document):
    """The runnable command paths of `pb --json`'s answer, plus the root. cobra's own `pb help` is not documented."""
    data = document.get('data', document)
    return ['pb'] + [entry['command'] for entry in data.get('commands', []) if entry['command'] != 'pb help']


def help_flags(document):
    """The flag names of one `pb <cmd> --help --json` answer (own and inherited)."""
    data = document.get('data', document)
    return {flag['name'] for flag in data.get('flags', [])} - HIDDEN_FLAGS


def first_document(text):
    """The first JSON object in `text`, whatever comes before or after it (a diagnostics line, a trailing note)."""
    start = text.index('{')  # ValueError when there is none
    return json.JSONDecoder().raw_decode(text[start:])[0]


def parse_help_dump(text):
    """The output of the on-device loop: `@@<command>` then that command's help JSON on one line, per command."""
    found, current = {}, None
    for line in text.splitlines():
        if line.startswith('@@'):
            current = line[2:].strip()
            found[current] = ''
        elif current is not None:
            found[current] += line
    return found


def compare(pages, commands, helps):
    """Every mismatch between the reference and the CLI, as sentences. `helps` is {command: help JSON text}."""
    problems = []
    groups = {command for command in pages if any(other.startswith(command + ' ') for other in commands)}
    for command in sorted(set(commands) - set(pages)):
        problems.append(f'`{command}` is in the CLI but has no reference page')
    for command in sorted(set(pages) - set(commands) - groups):
        problems.append(f'`{command}` has a reference page but the CLI has no such command')
    for command in sorted(set(commands) & set(pages)):
        try:
            offered = help_flags(first_document(helps.get(command, '')))
        except ValueError:
            problems.append(f'`{command} --help --json` did not answer JSON: {helps.get(command, "")[:200]!r}')
            continue
        documented = pages[command]
        if documented - offered:
            problems.append(f'`{command}`: documented but not in the CLI: {sorted("--" + f for f in documented - offered)}')
        if offered - documented:
            problems.append(f'`{command}`: in the CLI but not documented: {sorted("--" + f for f in offered - documented)}')
    return problems


def help_script(commands, pb='pb'):
    """A POSIX sh script printing `@@<command>` and the help JSON (one line) for each command; run on the machine."""
    lines = []
    for command in commands:
        words = command.split()[1:]
        if not all(re.fullmatch(r'[a-z0-9-]+', word) for word in words):
            raise ValueError(f'unexpected command name {command!r}')
        lines.append(f"echo '@@{command}'; {pb} {' '.join(words)} --help --json </dev/null 2>&1 | tr '\\n' ' '; echo")
    return '\n'.join(lines)


def last_document(text):
    """The last JSON object on its own line (or the whole text), None when there is none."""
    for candidate in [text.strip()] + [line for line in reversed(text.splitlines()) if line.strip().startswith('{')]:
        try:
            value = json.loads(candidate)
        except ValueError:
            continue
        if isinstance(value, dict):
            return value
    return None


def refusal_problems(label, result, json_mode, wants):
    """What is wrong with one refusal, as sentences (empty = good).

    wants: words (any one) the message must contain to say WHAT failed, e.g. the machine name or the flag.
    Text and JSON must both: fail (exit non-zero), name the failed thing and a next step, show no raw Go error and no bare 500;
    JSON also: a short snake_case code (error.code of the envelope; error_code of `pb exec --json`) and a message."""
    out = result.stdout + result.stderr
    problems = []
    if result.code == 0:
        problems.append(f'{label}: accepted (exit 0)')
    if RAW_GO.search(out):
        problems.append(f'{label}: a raw Go error shows: {RAW_GO.search(out)[0]!r} in {out[-300:]!r}')
    if BARE_500.search(out):
        problems.append(f'{label}: a bare server error shows: {BARE_500.search(out)[0]!r}')
    message = out
    if json_mode:
        document = last_document(result.stdout)
        if document is None:
            return problems + [f'{label}: --json printed no JSON document: {out[-300:]!r}']
        error = document.get('error')
        if isinstance(error, dict) and document.get('ok') is False:  # the envelope of every pb command
            code, message = error.get('code'), str(error.get('message', ''))
        elif document.get('error_code'):  # `pb exec --json` prints its own event
            code, message = document['error_code'], str(document.get('detail', ''))
        else:
            return problems + [f'{label}: --json says neither ok=false with error.code nor an error_code: {out[-300:]!r}']
        if not re.fullmatch(r'[a-z][a-z0-9_]*', str(code or '')):
            problems.append(f'{label}: the error code is {code!r}')
        if not message:
            problems.append(f'{label}: the error message is empty')
    if wants and not any(word.lower() in message.lower() for word in wants):
        problems.append(f'{label}: the message does not name what failed (none of {list(wants)}): {message[:300]!r}')
    if not NEXT_STEP.search(message):
        problems.append(f'{label}: the message names no next step: {message[:300]!r}')
    return problems
