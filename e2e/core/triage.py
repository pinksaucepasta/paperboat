"""Group a run's failures by signature: `python3 -m e2e triage <run-id|run-dir>`.

For every cell that did not pass (each attempt of it, `attempt-N` included) the decisive error lines are taken from
that cell's own transcript/process log, its diagnostics/doctor/service evidence and the server, edge and relay lines
of its own window that name its support references or machines. The first error is normalised (ids, timestamps,
durations, ports, paths, versions and counts stripped) and hashed; cells with the same signature are one root cause.
`<run dir>/triage.md` and `triage.json` list the signatures, most cells first, with a class guess (product / harness /
infra) per signature. The tracker file the harness collected for the cell (`tracker-events.json`) is searched for the
support references; nothing external is called, and when there is no such file the output says `tracker: not queried`
with a ready-to-run read-only lookup command for the operator's `pb-glitchtip-ro`. Everything written is redacted.
"""
import gzip
import hashlib
import json
import os
import re
from pathlib import Path

from e2e.core import verdict as V
from e2e.core.redact import Redactor

REDACT = Redactor()
SUPPORT_REF = re.compile(r'support_[0-9a-f]{8}-[0-9a-f-]{27}')
NAMED_FILES = ('last-unexpected-failure.txt', 'last-daemon-failure.txt', 'last-diagnostics-failure.txt',
               'last-setup-failure.json', 'start-failure.txt', 'paperboatd.log')
TAIL_BYTES = 8_000_000      # of a plain transcript/evidence log kept on each side of the scan
SCAN_BYTES = 32_000_000     # decompressed bytes of one server/tracker stream scanned for matches
EXCEPTION_FINAL = re.compile(r'(?:^|\s)(?:[\w.]+\.)?(CheckFailed|SetupError|CellTimeout|AssertionError|'
                             r'[\w]*Error|[\w]*Exception|KeyboardInterrupt):\s')
ERROR_WORDS = re.compile(r'(?i)\b(error|failed|failure|exception|traceback|timeout|timed out|refused|denied|'
                         r'unknown service operation|permission denied|fatal|not running|no such)\b')
MACHINE_WORD = re.compile(r'\b(?:[a-z][a-z0-9]*-(?:linuxpool|circlepool|macpool|winpool)-\d+(?:-[0-9a-f]+)?|'
                          r'(?:linuxpool|circlepool|macpool|winpool)-\d+(?:-[0-9a-f]+)?|az-box-[0-9a-z]+|'
                          r'(?:machine|subject|peer|target|source|box)-[A-Za-z0-9]+(?:-[A-Za-z0-9]+)+)\b')
JSON_MESSAGE = re.compile(r'"message"\s*:\s*"((?:[^"\\]|\\.)*)"')
JSON_CODE = re.compile(r'"code"\s*:\s*"([^"]+)"')
CAUSE = re.compile(r'pb: cause:\s*(.+)$')


def clean(text, limit=600):
    """One redacted, single-line, bounded text for the output files."""
    return ' '.join(REDACT(str(text)).split())[:limit]


def resolve_run_dir(value):
    path = Path(value)
    if not path.is_dir():
        path = Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs')) / str(value)
    if not path.is_dir():
        raise SystemExit(f'{value}: no such run directory (looked in {path.parent})')
    return path.resolve()


def _is_gz(path):
    return path.name.endswith('.gz')


def read_tail_lines(path, limit=TAIL_BYTES):
    """The lines of a (possibly huge) plain log: its last `limit` bytes; a .gz is streamed whole within the cap."""
    path = Path(path)
    if _is_gz(path):
        return [line for _, line in _iter_lines(path, limit)]
    try:
        size = path.stat().st_size
        with open(path, 'rb') as handle:
            if size > limit:
                handle.seek(size - limit)
                handle.readline()  # drop the partial line: half a line could be half a secret
            return handle.read().decode('utf-8', 'replace').splitlines()
    except OSError:
        return []


def _iter_lines(path, budget=SCAN_BYTES):
    """(line number, line) of a plain or gzipped log, stopping after `budget` bytes."""
    try:
        opener = gzip.open if _is_gz(Path(path)) else open
        total = 0
        with opener(path, 'rb') as handle:
            for number, raw in enumerate(handle, 1):
                total += len(raw)
                if total > budget:
                    return
                yield number, raw.decode('utf-8', 'replace').rstrip('\r\n')
    except OSError:
        return


def _load_lines(path):
    return read_tail_lines(path) if path.is_file() else []


# ---- normalisation: one cell's first error -> the text its signature is hashed from

_SUBS = [
    (r'/home/[^/\s]+/\.t3/worktrees/[^/\s]+/[^/\s]+/', ''),
    (r'(?:[^\s"\']*/)?\.t3/worktrees/[^/\s]+/[^/\s]+/', ''),
    (r'support_[0-9a-f-]{27,}', 'support_<id>'),
    (r'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}', '<uuid>'),
    (r'\b[a-z][a-z0-9]*-(?:linuxpool|circlepool|macpool|winpool)-\d+(?:-[0-9a-f]+)?\b', '<machine>'),
    (r'\b(?:linuxpool|circlepool|macpool|winpool)-\d+(?:-[0-9a-f]+)?\b', '<machine>'),
    (r'\baz-box-[0-9a-z]+\b', '<machine>'),
    (r'(--hostname[= ]\s*)[^\s"\']+', r'\1<machine>'),
    (r'/(?:tmp|temp)/pb-new(?:\.exe)?(?:-[0-9a-f]+)?', 'pb'),
    (r'\bpb-new(?:\.exe)?(?:-[0-9a-f]+)?\b', 'pb'),
    (r'\S*e2e-runs/[^\s"\']*', '<run>'),
    (r'[A-Za-z]:\\Users\\[^\s"\'\\]+(?:\\[^\s"\']*)?', '<home>'),
    (r'/var/folders/[^\s"\']*', '<tmp>'),
    (r'/tmp/[^\s"\']*', '<tmp>'),
    (r'https?://[^\s"\']+', '<url>'),
    (r'\b[0-9a-zA-Z.-]*machin-[^\s"\']*', '<domain>'),
    (r'\b[^\s"\']+\.example\.test\b[^\s"\']*', '<domain>'),
    (r'\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b', '<time>'),
    (r'\b\d{4}-\d{2}-\d{2}\b', '<date>'),
    (r'\b\d{2}:\d{2}:\d{2}Z\b', '<time>'),
    (r'\bonly\s+\d+\s+of\s+\d+\b', 'only <n> of <n>'),
    (r'\bafter\s+\d+(?:\.\d+)?\s*(?:ms|s|sec|seconds?|minutes?|min)\b', 'after <dur>'),
    (r'\b\d+(?:\.\d+)?\s*(?:ms|s|sec|seconds?|minutes?|min)\b', '<dur>'),
    (r'\bport\s+\d{2,5}\b', 'port <port>'),
    (r'\b(127\.0\.0\.1|localhost|\[::1\]|::1):\d{2,5}\b', r'\1:<port>'),
    (r'\bsignal\s+\d+\b', 'signal <n>'),
    (r'\b\d{4}\.\d{2}\.\d{2}\.\d+\b', '<version>'),
    (r'\b[0-9a-f]{40}\b', '<sha>'),
    (r'\b[0-9a-f]{16,}\b', '<hex>'),
    (r'\b(?=[0-9a-f]*\d)[0-9a-f]{6,}\b', '<hex>'),
    (r'\b[0-9a-f]{6,}-[0-9a-f]{4,}\b', '<id>'),
    (r'\b\d{4,}\b', '<n>'),
    (r'\be2e\.[\w.]*?\.(CheckFailed|SetupError|CellTimeout):', r'\1:'),
    (r'\b[\w]+\.[\w]+\.(CheckFailed|SetupError|CellTimeout):', r'\1:'),
]
_SUBS = [(re.compile(pattern, re.I), repl) for pattern, repl in _SUBS]


def normalise(text):
    """The stable error text of a line: ids, machines, timestamps, durations, ports, temp/run paths,
    versions and counts replaced, whitespace collapsed."""
    out = REDACT(str(text))
    for pattern, replacement in _SUBS:
        out = pattern.sub(replacement, out)
    out = re.sub(r'\s+', ' ', out).strip()
    return re.sub(r'^(?:<time>\s+)+', '', out)


def _message_of(text):
    match = JSON_MESSAGE.search(text)
    if not match:
        return None
    message = match.group(1).replace('\\n', ' ').replace('\\"', '"').replace('\\\\', '\\')
    code = JSON_CODE.search(text[:match.start()])
    return (f'{code.group(1)}: ' if code else '') + message


def signature_text(decisive, cause=None):
    """What cells are grouped by: a JSON error's code and message (stable where the command echo differs),
    else the whole decisive line; a following `pb: cause:` line joins it, normalised."""
    text = ' '.join(str(decisive).split())
    basis = _message_of(text) or text
    if cause and normalise(str(cause)) not in normalise(basis):
        basis += ' | ' + ' '.join(str(cause).split())
    return normalise(basis)[:500] or 'no decisive error line found'


def signature_id(normalised):
    return 'sig-' + hashlib.sha1(normalised.encode()).hexdigest()[:12]


# ---- class guess

def classify(text, verdict='', step=''):
    """(class, rule) for one cell, from its decisive lines and the step it failed at. Specific infra and
    product patterns outrank the generic harness ones: every failure's traceback touches e2e/ frames."""
    haystack = text + '\n' + step
    low = haystack.lower()
    if 'CellTimeout' in haystack and re.search(r'claim|queued for|waiting for|runner', low):
        return 'infra', 'CellTimeout while claiming'
    if 'queued for' in low:
        return 'infra', "'queued for' a runner"
    if re.search(r'only\s+\d+\s+of\s+\d+\s+machines are free', low):
        return 'infra', "'only 0 of N machines are free'"
    if 'does not answer over ssh' in low:
        return 'infra', "'does not answer over ssh'"
    if re.search(r'ssh[^\n]{0,40}connection refused|connection refused[^\n]{0,40}ssh', low):
        return 'infra', 'ssh connection refused'
    if re.search(r'runner[^\n]{0,60}unanswered|starts unanswered|unanswered[^\n]{0,40}runner', low):
        return 'infra', 'runner starts unanswered'
    if 'stopped answering' in low and ('claim' in low or 'setup' in low or verdict == V.SETUP_FAIL):
        return 'infra', 'runner stopped answering during a claim'
    if re.search(r'no free machine|no usable [^\n]{0,40}runner', low):
        return 'infra', 'no free runner to claim'
    if 'this needs an administrator' in low:  # the product refused an unprivileged call correctly: the caller must elevate
        return 'harness', "'This needs an administrator' (pb was run without sudo/elevation)"
    if 'unknown service operation' in low:
        return 'product', "'unknown service operation'"
    if re.search(r'offline[^\n]{0,60}(only after|must show within)', low):
        return 'product', 'Offline-bound failure'
    if re.search(r'pb daemon start exited|daemon[- ]start[^\n]{0,30}exit|daemon[^\n]{0,40}could not start', low):
        return 'product', 'daemon-start failure'
    if 'support_' in text and 'pb' in low and re.search(r'\bexit(?:ed)?\s*[1-9]\d*\b', low):
        return 'product', 'pb exit non-zero with a support_ reference'
    if 'SetupError' in text:
        return 'harness', 'SetupError'
    if re.search(r'stale[^\n]{0,40}wording|wording[^\n]{0,40}stale', low):
        return 'harness', "'stale expected wording'"
    if re.search(r'\bselftest', low):
        return 'harness', 'selftest-style error'
    finals = [line for line in text.splitlines()
              if re.search(r'(?:^|\s)[\w.]+(?:Error|Exception|Failed|Timeout|AssertionError):\s', line.strip())
              and not line.strip().endswith(('CheckFailed:', 'CellTimeout:'))]
    if 'Traceback' in text and '/e2e/' in text and finals and \
            not re.search(r'(CheckFailed|CellTimeout):\s', finals[-1]):
        return 'harness', 'Python traceback in e2e/ frames'
    return 'unclassified', 'no rule matched'


# ---- which cells: every non-PASS attempt directory of the run

def _parse_rel(rel):
    parts = rel.parts
    if len(parts) not in (3, 4) or not parts[2].isdigit():
        return None
    attempt = 1
    if len(parts) == 4:
        if not re.fullmatch(r'attempt-\d+', parts[3]):
            return None
        attempt = int(parts[3].split('-')[1])
    return {'id': parts[0], 'platform': parts[1], 'copy': int(parts[2]), 'attempt': attempt}


def _rel_of_record(record):
    directory = str(record.get('directory', ''))
    parts = [part for part in directory.replace('\\', '/').split('/') if part]
    test_id, platform, copy = record.get('id', ''), record.get('platform', ''), record.get('copy')
    if test_id in parts and platform in parts:
        from_id = parts.index(test_id)
        tail = parts[from_id:from_id + 4]
        if len(tail) >= 3 and tail[2].isdigit():
            return Path(*tail)
    attempt = record.get('attempt', 1) or 1
    rel = Path(str(test_id), str(platform), str(copy))
    return rel if attempt == 1 else rel / f'attempt-{attempt}'


def _records_of(run_dir):
    """attempts.json if the run has one (every attempt), else results.json expanded per attempt."""
    for name in ('attempts.json', 'results.json'):
        path = run_dir / name
        if not path.is_file():
            continue
        try:
            data = json.loads(path.read_text(errors='replace'))
        except (OSError, ValueError):
            return []
        records = []
        for record in data if isinstance(data, list) else []:
            if name == 'results.json' and record.get('attempts'):
                for sub in record['attempts']:
                    records.append({**record, **sub, 'failed_steps': sub.get('failed_steps', record.get('failed_steps', []))})
            else:
                records.append(record)
        return records
    return []


def collect_cells(run_dir):
    """Every non-PASS cell attempt of the run: from its result.json files, its transcript-only directories,
    and the run's attempt records (a cell that died before writing one is still a cell). PASS attempts
    are left out wherever they are seen."""
    run_dir = Path(run_dir)
    candidates, passed = {}, set()

    def add(rel, verdict, record):
        key = str(rel)
        if verdict == V.PASS:
            passed.add(key)
            candidates.pop(key, None)
            return
        if key in passed:
            return
        parsed = _parse_rel(rel)
        if not parsed:
            return
        old = candidates.get(key)
        if old and old.get('record') and not old['record'].get('_filesystem_only'):
            return
        candidates[key] = {**parsed, 'rel': rel, 'verdict': verdict or V.PROVISIONAL,
                           'record': record or {}, 'directory': run_dir / rel}

    for path in sorted(run_dir.rglob('result.json')):
        try:
            rel = path.parent.relative_to(run_dir)
        except ValueError:
            continue
        if not _parse_rel(rel):
            continue
        try:
            record = json.loads(path.read_text(errors='replace'))
        except (OSError, ValueError):
            record = {}
        verdict = record.get('verdict', '')
        add(rel, V.PROVISIONAL if verdict == V.PROVISIONAL else verdict, record)
    for name in ('transcript.log', 'process.log'):
        for path in sorted(run_dir.rglob(name)):
            try:
                rel = path.parent.relative_to(run_dir)
            except ValueError:
                continue
            if _parse_rel(rel) and str(rel) not in candidates and str(rel) not in passed:
                add(rel, V.PROVISIONAL, {'_filesystem_only': True})
    for record in _records_of(run_dir):
        if not isinstance(record, dict) or 'id' not in record:
            continue
        verdict = record.get('verdict', '')
        add(_rel_of_record(record), V.PROVISIONAL if verdict == V.PROVISIONAL else verdict, record)
    # a folded results record is the failing attempt itself; its sub-attempts were added above, so one
    # candidate per attempt directory stands even when the record that named it was the folded one.
    return sorted(candidates.values(), key=lambda c: (c['id'], c['platform'], c['copy'], c['attempt']))


# ---- evidence of one cell

def _rel(run_dir, path):
    try:
        return str(Path(path).relative_to(run_dir))
    except ValueError:
        return str(path)


def _server_files(directory):
    found = []
    for base in (directory / 'evidence', directory / 'evidence' / 'through-uninstall'):
        if not base.is_dir():
            continue
        for path in sorted(base.glob('*')):
            if path.is_file() and (path.name == 'server.log' or path.name == 'server.log.gz'
                                   or re.fullmatch(r'(edge|relay)-.+\.log(\.gz)?', path.name)):
                found.append(path)
    return found


def _tracker_files(directory):
    found = []
    for base in (directory / 'evidence', directory / 'evidence' / 'through-uninstall'):
        if not base.is_dir():
            continue
        for path in sorted(base.glob('*tracker*')):
            if path.is_file() and (path.suffix == '.json' or path.name.endswith('.json.gz')):
                found.append(path)
    return found


def _evidence_scan_files(directory):
    """Diagnostics, doctor, journal/service and daemon logs of this cell, newest saves of one machine
    included, older duplicate saves of the same stream dropped. Named daemon files (direct, or under a
    `== <path>` header in a logs stream) are candidates of their own."""
    evidence = directory / 'evidence'
    if not evidence.is_dir():
        return []
    logs = [path for path in evidence.rglob('*') if path.is_file()
            and ('.log' in path.name or path.name in NAMED_FILES or 'hostd' in path.name or 'host-child' in path.name)
            and path not in _server_files(directory)]
    def category(path):
        name = path.name.lower()
        if path.name in NAMED_FILES or 'hostd' in name or 'host-child' in name:
            return 'named'
        if 'diagnostic' in name:
            return 'diagnostics'
        if 'doctor' in name:
            return 'doctor'
        if any(word in name for word in ('journal', 'units', 'launchd', 'eventlog', 'service')):
            return 'journal'
        if any(word in name for word in ('daemon', 'docker', 'logs', 'runtime', 'state', 'status')):
            return 'daemon'
        return 'other'
    # one machine saved several times: keep the two newest saves of each stream (paths sort by save number)
    groups = {}
    for path in logs:
        parent = re.sub(r'^\d+-', '', path.parent.name)
        groups.setdefault((parent, path.name, category(path)), []).append(path)
    kept = []
    for paths in groups.values():
        kept += sorted(paths)[-2:]
    rank = {'named': 0, 'diagnostics': 1, 'doctor': 2, 'journal': 3, 'daemon': 4, 'other': 5}
    return sorted(kept, key=lambda p: (rank[category(p)], str(p)))[:40]


def _evidence_best(directory, run_dir):
    """The best error-ish line of each evidence category: (category, file, line, text)."""
    best = {}
    for path in _evidence_scan_files(directory):
        lines = read_tail_lines(path, 2_000_000)
        named_at = None
        for number, line in enumerate(lines, 1):
            header = re.search(r'==\s+(\S*(?:' + '|'.join(re.escape(name) for name in NAMED_FILES) +
                               r'|[^/\s]*hostd[^/\s]*|[^/\s]*host[-_]child[^/\s]*)\S*)', line)
            if header:
                named_at = number
                continue
            score = 0
            if re.match(r'\s*(no renewal|no such file|no line names|NOT COLLECTED|CUT SHORT)', line) or \
                    '"overall":"healthy"' in line.replace(' ', ''):
                score = 0
            elif named_at is not None and number - named_at <= 6 and line.strip() and not line.startswith('=='):
                score = 100 - (number - named_at)
            elif path.name in NAMED_FILES and line.strip() and 'saved ' not in line[:20]:
                score = 90
            elif re.search(r'"ok"\s*:\s*false', line):
                score = 80
            elif ERROR_WORDS.search(line):
                score = 40 + len(ERROR_WORDS.findall(line))
            if not score:
                continue
            category = 'named' if (header or named_at is not None and number - named_at <= 6
                                   or path.name in NAMED_FILES or 'hostd' in path.name) else \
                ('diagnostics' if 'diagnostic' in path.name else 'doctor' if 'doctor' in path.name else
                 'journal' if any(w in path.name for w in ('journal', 'units', 'launchd', 'eventlog', 'service'))
                 else 'daemon')
            old = best.get(category)
            if old is None or score > old[0]:
                best[category] = (score, _rel(run_dir, path), number, clean(line))
            if named_at is not None and number - named_at > 6:
                named_at = None
    return best


def _refs_and_machines(record, texts, directory):
    refs, machines = [], []
    def add_ref(ref):
        if ref not in refs:
            refs.append(ref)
    for ref in record.get('support_refs', []) or []:
        if SUPPORT_REF.fullmatch(str(ref)):
            add_ref(str(ref))
    for text in texts:
        for ref in SUPPORT_REF.findall(text):
            add_ref(ref)
        for machine in MACHINE_WORD.findall(text):
            if machine not in machines:
                machines.append(machine)
        for hostname in re.findall(r'--hostname[= ]\s*([^\s"\']+)', text):
            if hostname not in machines:
                machines.append(hostname)
    for label in record.get('devices', []) or []:
        for machine in MACHINE_WORD.findall(str(label)) + [str(label)]:
            if machine and ' ' not in machine and machine not in machines:
                machines.append(machine)
    evidence = directory / 'evidence'
    if evidence.is_dir():  # machine names in the evidence file names themselves
        for path in evidence.rglob('*'):
            for machine in MACHINE_WORD.findall(path.name):
                if machine not in machines:
                    machines.append(machine)
    return refs[:20], machines[:20]


# ---- the decisive line of one cell

def _needles(reason):
    reason = ' '.join(str(reason).split())
    reason = re.sub(r'^\d+ step\(s\) failed:\s*\[[^\]]*\]\s*', '', reason)
    found = []
    message = _message_of(reason)
    bodies = [message] if message else []
    bodies.append(reason.split('{')[0].strip())
    bodies.append(reason[:140])
    for body in bodies:
        body = re.sub(r'^(CheckFailed|SetupError|CellTimeout):\s*', '', body or '')
        wanted = normalise(body)
        if len(wanted) >= 12 and wanted[:100] not in found:
            found.append(wanted[:100])
        if len(wanted) >= 30 and wanted[:50] not in found:
            found.append(wanted[:50])
    return found


def _line_rank(line):
    if re.search(r'\]\s*\$ ', line):  # a command echo: the command, not its failure
        return 6
    if 'step failed in cleanup:' in line:
        return 0
    if EXCEPTION_FINAL.search(line):
        return 1
    if 'step failed' in line:
        return 2
    if 'stdout:' in line and '{' in line:
        return 3
    return 4


def _traceback_blocks(lines):
    """[(final index, block lines)] of every Traceback block: the exception line that ends it."""
    blocks, start = [], None
    for index, line in enumerate(lines):
        if line.strip() == 'Traceback (most recent call last):':
            start = index
        elif start is not None and line.strip() and not line[0].isspace() and 'File "' not in line:
            blocks.append((index, lines[start:index + 1]))
            start = None
    return blocks


def _cause(record, lines, index):
    for window in (lines[index + 1:index + 21], lines[max(0, index - 20):index]):
        for line in window:
            match = CAUSE.search(line)
            if match:
                return clean(match.group(1), 300)
    match = CAUSE.search(str(record.get('reason', '')) + '\n' +
                         '\n'.join(str(item.get('reason', '')) for item in record.get('failed_steps', []) or []))
    return clean(match.group(1), 300) if match else None


def _timeout_context(lines, index, rel):
    """The last lines before the traceback that ends in the timeout: what the cell was waiting on."""
    start = index
    for number in range(index, -1, -1):
        if lines[number].strip() == 'Traceback (most recent call last):':
            start = number
            break
    context = []
    for number in range(start - 1, -1, -1):
        line = lines[number]
        if not line.strip() or line.strip().startswith(('File "', 'raise ', 'Traceback')) or \
                set(line.strip()) == {'^'}:
            continue
        context.append({'file': rel, 'line': number + 1, 'text': clean(line, 300)})
        if len(context) >= 8:
            break
    return list(reversed(context))


def _block(lines, index):
    """The decisive line plus its JSON continuation on the next physical line(s), when it has one
    (a pb `--json` failure printed under the CheckFailed line that wraps it)."""
    out = [lines[index]]
    if index + 1 < len(lines) and lines[index + 1].lstrip().startswith('{'):
        out.append(lines[index + 1])
        for following in lines[index + 2:index + 8]:
            if not following.strip() or re.match(r'\d{2}:\d{2}:\d{2}Z\b', following) or \
                    following.lstrip().startswith('pb:'):
                break
            out.append(following)
    return '\n'.join(out)


def _pick_decisive(record, run_dir, directory, sources, evidence_best):
    """(decisive {file,line,text}, cause, timeout context, traceback text) for one cell."""
    failed = record.get('failed_steps') or []
    non_cleanup = [item for item in failed if not str(item.get('step', '')).startswith('cleanup')]
    chosen = non_cleanup[0] if non_cleanup else (failed[0] if failed else None)
    reason = str(chosen.get('reason', '')) if chosen else str(record.get('reason', '') or '')
    needles = _needles(reason)
    best = None  # (rank, source order, index, rel, line)
    if needles:
        for order, (rel, lines) in enumerate(sources):
            for index, line in enumerate(lines):
                found = normalise(line)
                if any(needle in found for needle in needles):
                    candidate = (_line_rank(line), order, index, rel, line)
                    if best is None or candidate[:3] < best[:3]:
                        best = candidate
    if best is not None:
        _, order, index, rel, line = best
        lines = sources[order][1]
        cause = _cause(record, lines, index)
        context = _timeout_context(lines, index, rel) if 'CellTimeout' in line or 'CellTimeout' in reason else []
        frames = '\n'.join(lines[max(0, index - 12):index + 1]) if 'Traceback' in '\n'.join(lines[max(0, index - 12):index]) else line
        return {'file': rel, 'line': index + 1, 'text': clean(_block(lines, index), 900)}, cause, context, frames
    for order, (rel, lines) in enumerate(sources):  # the first traceback that is not cleanup's own
        blocks = _traceback_blocks(lines)
        for index, block in blocks:
            final = lines[index]
            if 'cleanup' in final.lower() and len(blocks) > 1:
                continue
            cause = _cause(record, lines, index)
            context = _timeout_context(lines, index, rel) if 'CellTimeout' in final else []
            return {'file': rel, 'line': index + 1, 'text': clean(_block(lines, index), 900)}, cause, context, '\n'.join(block)
        if blocks:
            index, block = blocks[0]
            return {'file': rel, 'line': index + 1, 'text': clean(_block(lines, index), 900)}, \
                _cause(record, lines, index), _timeout_context(lines, index, rel), '\n'.join(block)
    for order, (rel, lines) in enumerate(sources):
        for index, line in enumerate(lines):
            if 'step failed' in line:
                return {'file': rel, 'line': index + 1, 'text': clean(line)}, _cause(record, lines, index), [], line
    if evidence_best:
        _, category_best = next(iter(sorted(evidence_best.items(), key=lambda item: -item[1][0])))
        score, file, number, text = category_best
        return {'file': file, 'line': number, 'text': text}, None, [], text
    if reason:
        return {'file': _rel(run_dir, directory / 'result.json'), 'line': 1, 'text': clean(reason)}, None, [], reason
    for rel, lines in sources:
        for index in range(len(lines) - 1, -1, -1):
            if lines[index].strip():
                return {'file': rel, 'line': index + 1, 'text': clean(lines[index])}, None, [], lines[index]
    return {'file': _rel(run_dir, directory), 'line': 1, 'text': ''}, None, [], ''


# ---- server window and tracker of one cell

def _scan_matches(directory, run_dir, files, needles, per_file=3, total=15):
    matches = []
    if not needles:
        return matches
    for path in files:
        got = 0
        for number, line in _iter_lines(path):
            if got >= per_file or len(matches) >= total:
                break
            if any(needle in line for needle in needles):
                matches.append({'file': _rel(run_dir, path), 'line': number, 'text': clean(line, 300)})
                got += 1
    return matches


def _tracker_info(directory, run_dir, refs):
    files = _tracker_files(directory)
    lookup = None
    if refs:
        lookup = ("~/bin/pb-glitchtip-ro -c \"select issue_id,title,level from issue_events_issueevent "
                  f"where data::text like '%{refs[0]}%';\"")
    if not files:
        return {'status': 'not queried', 'file': None, 'matches': 0, 'refs': refs, 'lookup_command': lookup}
    matches = _scan_matches(directory, run_dir, files, refs, per_file=10_000, total=10_000) if refs else []
    return {'status': 'found in collected tracker-events.json' if matches else
            'collected tracker-events.json has no match for the support refs',
            'file': _rel(run_dir, files[0]), 'matches': len(matches), 'refs': refs,
            'lookup_command': None if matches else lookup,
            'samples': matches[:3]}


def cell_triage(run_dir, candidate):
    """One cell's triage record: decisive line, signature, class guess, refs, machines, evidence paths."""
    run_dir, directory, record = Path(run_dir), candidate['directory'], candidate.get('record', {})
    rel = candidate['rel']
    sources = []
    for name in ('transcript.log', 'process.log'):
        path = directory / name
        if path.is_file():
            sources.append((_rel(run_dir, path), _load_lines(path)))
    evidence_best = _evidence_best(directory, run_dir)
    top_texts = []
    evidence = directory / 'evidence'
    if evidence.is_dir():
        for path in sorted(evidence.glob('*')):
            if path.is_file() and path.suffix in ('.txt', '.log') and path.name not in _server_files(directory):
                top_texts.append('\n'.join(read_tail_lines(path, 200_000)))
        window = evidence / 'through-uninstall' / 'window.txt'
        if window.is_file():
            top_texts.append(window.read_text(errors='replace'))
    refs, machines = _refs_and_machines(record, [line for _, lines in sources for line in lines] + top_texts,
                                        directory)
    decisive, cause, timeout_context, frames = _pick_decisive(record, run_dir, directory, sources, evidence_best)
    for ref in SUPPORT_REF.findall(decisive['text'] + (cause or '')):
        if ref not in refs:
            refs.append(ref)
    server_matches = _scan_matches(directory, run_dir, _server_files(directory), refs + machines)
    tracker = _tracker_info(directory, run_dir, refs)
    supporting = [{'kind': category, 'file': file, 'line': number, 'text': text}
                  for category, (score, file, number, text) in sorted(evidence_best.items())]
    evidence_paths = sorted({decisive['file']} | {item['file'] for item in supporting} |
                            {item['file'] for item in server_matches} |
                            ({tracker['file']} if tracker['file'] else set()))
    step = str(record.get('step', '') or '')
    classify_text = '\n'.join([step, decisive['text'], cause or '', frames] +
                              [item['text'] for item in timeout_context])
    guess, rule = classify(classify_text, candidate['verdict'], step)
    normalised = signature_text(decisive['text'], cause)
    attempt = candidate['attempt']
    return {'id': candidate['id'], 'platform': candidate['platform'], 'copy': candidate['copy'],
            'attempt': attempt, 'label': f"{candidate['id']} {candidate['platform']} #{candidate['copy']}" +
            (f" attempt-{attempt}" if attempt > 1 else ''),
            'verdict': candidate['verdict'], 'step': step, 'directory': str(rel),
            'decisive': decisive, 'cause': cause, 'supporting': supporting,
            'timeout_context': timeout_context, 'server_matches': server_matches,
            'support_refs': refs, 'machine_names': machines, 'evidence_paths': evidence_paths,
            'tracker': tracker, 'signature': signature_id(normalised), 'normalised': normalised,
            'class_guess': guess, 'class_rule': rule}


# ---- grouping and output

def _signature_class(members):
    order = {'product': 0, 'harness': 1, 'infra': 2, 'unclassified': 3}
    counts = {}
    for member in members:
        counts[member['class_guess']] = counts.get(member['class_guess'], 0) + 1
    guess = sorted(counts, key=lambda name: (-counts[name], order[name]))[0]
    rule = next(member['class_rule'] for member in members if member['class_guess'] == guess)
    return guess, rule


def triage_run(run_dir, out_dir=None):
    """(signatures, cells): group every non-PASS attempt of the run by signature, most cells first."""
    run_dir = Path(run_dir)
    cells = [cell_triage(run_dir, candidate) for candidate in collect_cells(run_dir)]
    groups = {}
    for cell in cells:
        groups.setdefault(cell['normalised'], []).append(cell)
    signatures = []
    for normalised, members in groups.items():
        members.sort(key=lambda c: (c['id'], c['platform'], c['copy'], c['attempt']))
        guess, rule = _signature_class(members)
        signatures.append({'signature': signature_id(normalised), 'normalised': normalised,
                           'class_guess': guess, 'class_rule': rule, 'cells': members,
                           'support_refs': sorted({ref for c in members for ref in c['support_refs']}),
                           'evidence_paths': sorted({path for c in members for path in c['evidence_paths']})})
    signatures.sort(key=lambda item: (-len(item['cells']), item['signature']))
    return signatures, cells


def _cell_lines(cell):
    lines = [f"- {cell['label']}: {cell['verdict']}" + (f" step: {cell['step']}" if cell['step'] else ''),
             f"  - decisive: {cell['decisive']['file']}:{cell['decisive']['line']}: {cell['decisive']['text']}"]
    if cell['cause']:
        lines.append(f"  - cause: {cell['cause']}")
    for item in cell['timeout_context']:
        lines.append(f"  - waiting on ({item['file']}:{item['line']}): {item['text']}")
    for item in cell['supporting']:
        lines.append(f"  - {item['kind']} ({item['file']}:{item['line']}): {item['text']}")
    for item in cell['server_matches'][:3]:
        lines.append(f"  - server ({item['file']}:{item['line']}): {item['text']}")
    tracker = cell['tracker']
    if tracker['status'] == 'not queried':
        lines.append(f"  - tracker: not queried" +
                     (f" (lookup: `{tracker['lookup_command']}`)" if tracker['lookup_command'] else '') +
                     (f"; support refs: {', '.join(tracker['refs'])}" if tracker['refs'] else ''))
    else:
        lines.append(f"  - tracker: {tracker['status']} ({tracker['file']}, {tracker['matches']} match(es))")
    lines.append(f"  - evidence: {', '.join(cell['evidence_paths'])}")
    return lines


def render_md(run_dir, signatures, cells):
    lines = [f'# Triage for {Path(run_dir).name}', '',
             f'{len(cells)} non-PASS cell attempt(s) in {len(signatures)} failure signature(s).', '',
             '| Signature | Cells | Class guess | Normalised error |', '|---|---|---|---|']
    for item in signatures:
        lines.append(f"| {item['signature']} | {len(item['cells'])} | {item['class_guess']} | "
                     f"{item['normalised'].replace('|', chr(92) + '|')} |")
    for item in signatures:
        lines += ['', f"## {item['signature']} — {item['class_guess']} ({len(item['cells'])} cell(s))", '',
                  f"Rule: {item['class_rule']}", '', 'Normalised error:', '', f"`{item['normalised']}`", '']
        lines.append(f"Support refs: {', '.join(item['support_refs']) or 'none seen'}")
        for cell in item['cells']:
            lines.append('')
            lines += _cell_lines(cell)
    return '\n'.join(lines) + '\n'


def write_triage(run_dir, out_dir=None):
    """Write triage.md and triage.json for a run. Returns {'signatures': [...], 'cells': n, 'out': Path}."""
    run_dir = Path(run_dir)
    signatures, cells = triage_run(run_dir)
    out = Path(out_dir) if out_dir else run_dir
    out.mkdir(parents=True, exist_ok=True)
    document = {'run': run_dir.name, 'non_pass_cells': len(cells),
                'signatures': [{key: value for key, value in item.items() if key != 'cells'} |
                               {'cells': [{key: cell[key] for key in
                                           ('id', 'platform', 'copy', 'attempt', 'label', 'verdict', 'step', 'directory',
                                            'decisive', 'cause', 'supporting', 'timeout_context', 'server_matches',
                                            'support_refs', 'machine_names', 'evidence_paths', 'tracker',
                                            'class_guess', 'class_rule')}
                                          for cell in item['cells']]} for item in signatures]}
    (out / 'triage.json').write_text(json.dumps(document, indent=1, default=str) + '\n')
    (out / 'triage.md').write_text(render_md(run_dir, signatures, cells))
    return {'signatures': signatures, 'cells': len(cells), 'out': out}


def run(value, out=''):
    """`e2e triage <run-id|run-dir> [--out DIR]`: write the triage files and print the summary table."""
    run_dir = resolve_run_dir(value)
    result = write_triage(run_dir, Path(out) if out else None)
    signatures = result['signatures']
    print(f"triage: {result['cells']} non-PASS cell attempt(s), {len(signatures)} signature(s) -> "
          f"{result['out'] / 'triage.md'}", flush=True)
    if not signatures:
        print('triage: every cell passed')
        return 0
    print('| Signature | Cells | Class guess | Normalised error |')
    print('|---|---|---|---|')
    for item in signatures[:20]:
        print(f"| {item['signature']} | {len(item['cells'])} | {item['class_guess']} | "
              f"{item['normalised'].replace('|', chr(92) + '|')} |")
    return 0


if __name__ == '__main__':
    raise SystemExit(run(__import__('sys').argv[1]))
