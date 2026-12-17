"""Plan cells, run them in parallel as independent processes, and report N/copies per test and platform."""
import concurrent.futures as futures
import json
import os
from pathlib import Path
import subprocess
import sys
import threading
import time

from e2e.core import meta, plan as plans, verdict as V
from e2e.core.cell import CLEANUP_GRACE, SETUP_BUDGET
from e2e.core.context import QUEUE_WAIT, RUNNER_WAIT
from e2e.fixtures import durations

ROOT = Path(__file__).resolve().parents[2]


def longest_first(cells, data=None):
    """The same cells, in the order they are started: rows nobody has measured on the platform first (the longest they
    can take is their declared timeout, so the one that may take longest goes first), then by measured p95, longest
    first. A tie goes by id and platform, and the copies of a row stay together. `data`: durations.json."""
    if data is None:
        try:
            data = durations.load()
        except (OSError, ValueError):
            data = {'cells': {}, 'tests': {}}  # nothing measured: every row goes by its declared timeout

    def key(cell):
        test, platform, copy = cell
        p95 = durations.measured_p95(data, test.id, platform)
        return (0, -test.timeout, test.id, platform, copy) if p95 is None else (1, -p95, test.id, platform, copy)
    return sorted(cells, key=key)


def plan(tests, ids=None, platforms=None, copies=3, data=None):
    """[(Test, platform, copy)] in the order they start (longest first). Asking for an unknown id, or a selection with
    no cells, is an error."""
    unknown = sorted(set(ids or ()) - set(tests))
    if unknown:
        raise ValueError(f'no such test: {", ".join(unknown)}')
    cells = [(tests[test_id], platform, copy)
             for test_id in sorted(ids or tests)
             for platform in tests[test_id].platforms if not platforms or platform in platforms
             for copy in range(1, plans.copies_of(test_id, copies) + 1)]
    if not cells:
        raise ValueError('the selection has no cells')
    return longest_first(cells, data)


def plan_grouped(tests, ids=None, platforms=None, copies=3, data=None):
    """The cells of `e2e run --grouped`: the group cells (longest first), then the cells of their own as plan() orders
    them. Every group cell is one process; every row of it still gets a record."""
    # packed: a group's rows that allow containers without systemd are a cell of their own (`<name>-box`)
    groups, own = plans.group_cells(tests, ids, platforms, copies, containers=plans.packs(), limit=plans.LIMIT)
    table = plans.measured()
    groups.sort(key=lambda group: (-plans.group_cost(group, table, None)['seconds'], group.name, group.platform, group.copy))
    return groups + (longest_first(own, data) if own else [])


def cell_directory(run_dir, test, platform, copy, attempt=1):
    """Where a cell's attempt keeps its files. The first attempt is the cell's directory itself; a rerun (`e2e rerun`) is
    `attempt-N` inside it, so no attempt ever shares a file with another."""
    directory = Path(run_dir) / test.id / platform / str(copy)
    return directory if attempt == 1 else directory / f'attempt-{attempt}'


def launch(run_dir, run_id, test, platform, copy, broken, operator_lock, announce, extra_env=None, attempt=1):
    directory = cell_directory(run_dir, test, platform, copy, attempt)
    directory.mkdir(parents=True, exist_ok=True)
    argv = [sys.executable, '-m', 'e2e', 'cell', test.id, platform, str(copy),
            '--run-id', run_id, '--directory', str(directory), '--break', broken]
    lock = operator_lock if test.operator else None
    if lock:
        lock.acquire()  # operator-login drivers run one at a time
    try:
        announce(f'start {test.id} {platform} #{copy}')
        with open(directory / 'process.log', 'ab') as output:  # append: a log is never truncated
            process = subprocess.Popen(argv, cwd=ROOT, stdout=output, stderr=subprocess.STDOUT,
                                       stdin=subprocess.DEVNULL, start_new_session=True,
                                       env=dict(os.environ, E2E_RUN_DIR=str(run_dir), **(extra_env or {}), **plans.cell_env([test.id])))
            hung = False
            try:
                process.wait(QUEUE_WAIT + RUNNER_WAIT + SETUP_BUDGET + test.timeout + CLEANUP_GRACE)
            except subprocess.TimeoutExpired:
                hung = True
                process.terminate()
                try:
                    process.wait(CLEANUP_GRACE)
                except subprocess.TimeoutExpired:
                    os.killpg(process.pid, 9)
                    process.wait()
    finally:
        if lock:
            lock.release()
    from e2e.fixtures import blacksmith, netblock  # imported late: core does not depend on the fixtures
    stuck = netblock.recover(directory, announce)  # first: a killed cell cannot lift its own network block
    spend = blacksmith.sweep(directory, announce)  # a killed cell cannot free its own VM
    from e2e.fixtures import macsudo
    left = macsudo.sweep(directory, announce)  # nor take back the sudo rule it gave its throwaway user
    record = read_result(directory, test, platform, copy, process.returncode, hung)
    record['attempt'] = attempt
    if left:
        record.setdefault('leftovers', []).append(left)
        (directory / 'result.json').write_text(json.dumps(record, indent=1, default=str) + '\n')
    if stuck:
        record_blocks(directory, record, stuck)
    if spend:
        record_spend(directory, record, spend, announce)
    announce(f'{record["verdict"]:10} {test.id} {platform} #{copy} {record.get("seconds", "?")}s '
             f'{record.get("step", "")} {record.get("reason", "")[:200]}')
    return record


def launch_group(run_dir, run_id, group, broken, announce, extra_env=None):
    """One grouped cell (core/group.py) in its own process. -> the records of its rows and of the cell itself: a row
    that wrote no result, because the process died first, is SETUP-FAIL, as any cell without one."""
    from e2e.core import group as G
    directory = Path(run_dir) / G.group_dir(group.name) / group.platform / str(group.copy)
    directory.mkdir(parents=True, exist_ok=True)
    argv = [sys.executable, '-m', 'e2e', 'group', group.name, group.platform, str(group.copy), '--rows', ','.join(group.ids),
            '--run-id', run_id, '--run-dir', str(run_dir), '--directory', str(directory),
            '--break', ','.join(f'{key}:{name}' for key, name in (broken or {}).items() if key in group.ids)]
    announce(f'start group {group.name} {group.platform} #{group.copy}: {" ".join(group.ids)}')
    budget = QUEUE_WAIT + RUNNER_WAIT + SETUP_BUDGET + sum(test.timeout for test in group.tests) + CLEANUP_GRACE
    with open(directory / 'process.log', 'ab') as output:
        process = subprocess.Popen(argv, cwd=ROOT, stdout=output, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
                                   start_new_session=True,
                                   env=dict(os.environ, E2E_RUN_DIR=str(run_dir), **(extra_env or {}), **plans.cell_env(group.ids)))
        hung = False
        try:
            process.wait(budget)
        except subprocess.TimeoutExpired:
            hung = True
            process.terminate()
            try:
                process.wait(CLEANUP_GRACE)
            except subprocess.TimeoutExpired:
                os.killpg(process.pid, 9)
                process.wait()
    from e2e.fixtures import blacksmith, macsudo, netblock  # imported late: core does not depend on the fixtures
    stuck = netblock.recover(directory, announce)
    spend = blacksmith.sweep(directory, announce)
    left = macsudo.sweep(directory, announce)
    # the exit code is the worst verdict of all rows: it says nothing about one row that wrote its own final result
    records = [read_result(G.row_directory(run_dir, test.id, group.platform, group.copy), test, group.platform,
                           group.copy, 0, False) for test in group.tests]
    cell = meta.Test(G.cell_id(group.name), '', (group.platform,), (), 0, (), {}, False, __name__, None)
    records.append(read_result(directory, cell, group.platform, group.copy, 0, hung))
    cell_record = records[-1]
    cell_record.setdefault('rows', list(group.ids))  # even when the process died before it wrote them: `fold` needs them
    if left:
        cell_record.setdefault('leftovers', []).append(left)
    if stuck:
        cell_record.setdefault('leftovers', []).extend(message for message in stuck if message not in cell_record.get('leftovers', []))
    if spend:
        record_spend(directory, cell_record, spend, announce)
    (directory / 'result.json').write_text(json.dumps(cell_record, indent=1, default=str) + '\n')
    for record in records:
        announce(f'{record["verdict"]:10} {record["id"]} {group.platform} #{group.copy} {record.get("seconds", "?")}s '
                 f'{record.get("step", "")} {record.get("reason", "")[:200]}')
    return records


def record_blocks(directory, record, stuck):
    """Blocks that could not be verified removed are left behind, loudly, whatever the cell's own cleanup said."""
    left = record.setdefault('leftovers', [])
    left += [message for message in stuck if message not in left]
    (Path(directory) / 'result.json').write_text(json.dumps(record, indent=1, default=str) + '\n')


def record_spend(directory, record, spend, announce):
    """The final account of the cell's paid VMs, in its record and result.json."""
    from e2e.fixtures import blacksmith
    record['blacksmith'] = spend
    for entry in spend:
        if entry['state'] != 'unconfirmed':
            continue
        message = blacksmith.loud(entry)
        announce(f'{record["id"]} {record["platform"]} #{record["copy"]}: {message}')
        if not any(blacksmith.LOUD in item and str(entry['host']) in item for item in record.get('leftovers', [])):
            record.setdefault('leftovers', []).append(message)
    (Path(directory) / 'result.json').write_text(json.dumps(record, indent=1, default=str) + '\n')


def spend_lines(records):
    """The run's paid VMs for report.md; anything not confirmed destroyed comes first."""
    from e2e.fixtures import blacksmith
    spent = [(r, entry) for r in records for entry in r.get('blacksmith', [])]
    if not spent:
        return []
    open_ones = [(r, entry) for r, entry in spent if entry['state'] not in ('freed', 'not started')]
    total = round(sum(entry.get('minutes') or 0 for _, entry in spent), 1)
    lines = ['', '## Blacksmith runners (paid by the minute)',
             f'{len(spent)} take(s), {total} min from the take to its end.']
    if open_ones:
        lines.append(f'**{blacksmith.LOUD}: {len(open_ones)} not confirmed destroyed. Check `runner board`.**')
    for r, entry in sorted(spent, key=lambda pair: (pair[1] not in [e for _, e in open_ones], pair[0]['id'],
                                                    pair[0]['platform'], pair[0]['copy'])):
        lines.append(f'- {r["id"]} {r["platform"]} #{r["copy"]}: {entry["host"] or "no host"} ({entry["os"]}), '
                     f'{entry.get("minutes")} min, {entry["state"]}'
                     + (f': {entry["detail"]}' if entry['state'] != 'freed' else ''))
    return lines


def read_result(directory, test, platform, copy, code, hung):
    """The cell's own record. A cell that left none, or whose exit code disagrees, never counts as PASS."""
    path = Path(directory) / 'result.json'
    unfinished = False
    try:
        record = json.loads(path.read_text())
        if record['verdict'] == V.PROVISIONAL:
            unfinished, record['verdict'] = True, record.pop('provisional_verdict')
        assert record['verdict'] in V.VERDICTS
    except (OSError, ValueError, KeyError, AssertionError):
        unfinished = False
        record = {'id': test.id, 'platform': platform, 'copy': copy, 'verdict': V.SETUP_FAIL,
                  'step': 'the cell process wrote no result', 'reason': f'exit {code}; see process.log',
                  'directory': str(directory)}
    ended = f'its process ended {code} (hung={hung})'
    if unfinished:  # what the cell had so far stands, except a PASS: cleanup could still have failed it
        said = f'the cell never finished its cleanup: {ended}'
        record['reason'] = f'{record["reason"]} | {said}' if record.get('reason') else said
        if record['verdict'] == V.PASS:
            record['verdict'] = V.FAIL
    elif record['verdict'] == V.PASS and (code != 0 or hung):
        record.update(verdict=V.FAIL, reason=f'the cell said PASS but {ended}')
    return record


def needs_broken(cell, need='broken-candidate'):
    """Whether a row of the cell needs a build made in the background: G-25's broken candidates, or a dev build (G-64)."""
    return any(need in test.needs for test in (cell.tests if isinstance(cell, plans.Group) else (cell[0],)))


def needs_dev(cell):
    return needs_broken(cell, 'dev-build')


def cell_key(record):
    return (record['id'], record['platform'], record['copy'])


def run(run_dir, run_id, cells, jobs, broken=None, announce=print, broken_env=None, previous=(), left=None, dev_env=None,
        limits=None):
    """broken: {test_id: sabotage name}. Returns the records of every attempt; results.json and report.md are rewritten as
    they come. A cell is (Test, platform, copy), or a plan.Group: one process for its rows (`e2e run --grouped`).
    broken_env: () -> env, called (it waits for the background build) only before a cell that needs the broken candidates
    starts; those cells go last, so no slot idles while they build.
    previous: the attempts an earlier `run` of this run dir made. A plain cell in `cells` that has one is a rerun: its next
    attempt, in its own `attempt-N` directory, same copy number.
    left: a list the runner keeps to the cells that have not finished (fixtures/poolwatch.py starts runners for them).
    dev_env: () -> env, as broken_env, before a cell that needs a dev build (build.dev_env).
    limits: {job pool (plan.job_pool): cells at once}, what a pool of real runners holds (macOS 10): a cell beyond it
    waits holding nothing, never in a claim whose wait for a runner (context.RUNNER_WAIT) runs out."""
    run_dir = Path(run_dir)
    run_dir.mkdir(parents=True, exist_ok=True)
    operator_lock, write_lock, records = threading.Lock(), threading.Lock(), list(previous)
    attempts = {}
    for record in previous:
        attempts[cell_key(record)] = max(attempts.get(cell_key(record), 0), record.get('attempt', 1))

    def say(text):
        with write_lock:
            line = f'{time.strftime("%H:%M:%S", time.gmtime())}Z {text}'
            announce(line, flush=True) if announce is print else announce(line)
            with open(run_dir / 'progress.log', 'a') as log:
                log.write(line + '\n')

    pool = futures.ThreadPoolExecutor(max_workers=jobs)
    gates = {name: threading.BoundedSemaphore(count) for name, count in (limits or {}).items()}

    def start(cell):
        gate = gates.get(plans.job_pool(cell.platform if isinstance(cell, plans.Group) else cell[1]))
        if gate is None:
            return started(cell)
        with gate:
            return started(cell)

    def started(cell):
        extra = {}
        if broken_env and needs_broken(cell):
            try:
                extra = broken_env()
            except V.SetupError as problem:  # the cell starts without them and fails by itself
                say(f'broken update candidates: {problem}')
        if dev_env and needs_dev(cell):
            try:
                extra = dict(extra, **dev_env())
            except V.SetupError as problem:  # the cell starts with the run's build and says it needs a dev one
                say(f'dev build: {problem}')
        if isinstance(cell, plans.Group):
            return launch_group(run_dir, run_id, cell, broken, say, extra)
        test, platform, copy = cell
        attempt = attempts.get((test.id, platform, copy), 0) + 1
        return [launch(run_dir, run_id, test, platform, copy, (broken or {}).get(test.id, ''), operator_lock, say, extra,
                       **({'attempt': attempt} if attempt > 1 else {}))]
    if broken_env or dev_env:
        cells = sorted(cells, key=lambda cell: needs_broken(cell) or needs_dev(cell))  # stable: False first
    try:
        if left is not None:
            left[:] = cells
        waiting = {pool.submit(start, cell): cell for cell in cells}
        planned = len(attempts) + sum(len(cell.tests) + 1 if isinstance(cell, plans.Group) else 1 for cell in cells
                                      if isinstance(cell, plans.Group) or (cell[0].id, cell[1], cell[2]) not in attempts)
        for done in futures.as_completed(waiting):
            if left is not None:
                left.remove(waiting[done])
            records.extend(done.result())
            with write_lock:
                write_report(run_dir, records, planned)
    except (KeyboardInterrupt, SystemExit):  # Ctrl-C, SIGTERM: cells not started never start, so the caller can free their hosts
        pool.shutdown(wait=False, cancel_futures=True)
        raise
    except BaseException:
        pool.shutdown()  # as the `with` did: the other cells finish before the error shows
        raise
    pool.shutdown()
    return records


def settle_cell(attempts):
    """One record from the attempts of one cell (see fold)."""
    attempts = sorted(attempts, key=lambda record: record.get('attempt', 1))
    if len(attempts) == 1:
        return attempts[0]
    verdict = V.settled(record['verdict'] for record in attempts)
    deciding = [record for record in attempts if record['verdict'] == verdict]
    record = dict(deciding[0] if verdict == V.FAIL else deciding[-1])
    record['attempts'] = [{'attempt': a.get('attempt', 1), 'verdict': a['verdict'], 'step': a.get('step', ''),
                           'reason': a.get('reason', '')[:600], 'seconds': a.get('seconds'),
                           'directory': a.get('directory', '')} for a in attempts]
    return record


def group_attempt(attempts, rows):
    """The attempt a group cell's own record (fixture setup, cleanup: `CELL-...`) gets when `e2e rerun` ran its rows again:
    the worst of its rows' settled verdicts. Nothing is stored; fold derives it each time."""
    verdict = V.worst(row['verdict'] for row in rows)
    return {**attempts[-1], 'verdict': verdict, 'attempt': max(a.get('attempt', 1) for a in attempts) + 1,
            'step': 'its rows were rerun', 'failed_steps': [], 'derived': True,
            'reason': 'its rows after the rerun: ' + ', '.join(f'{row["id"]} {row["verdict"]}' for row in rows)}


def fold(records):
    """One record per cell from the records of every attempt (`attempt`, 1 when missing), in the order the cells first
    appear. A cell with one attempt is its record. With more, its verdict is V.settled: a FAIL in any attempt stays FAIL
    (that attempt's record, its evidence and reason, is the cell's), a SETUP-FAIL is cleared only by a later PASS (the
    last PASS). `attempts` lists every attempt, so a later one never hides an earlier.
    A group's own record that is not PASS, once any of its rows ran again, has one more attempt: group_attempt."""
    cells = {}
    for record in records:
        cells.setdefault(cell_key(record), []).append(record)
    folded = {key: settle_cell(attempts) for key, attempts in cells.items() if not key[0].startswith('CELL-')}
    for key, attempts in cells.items():
        if not key[0].startswith('CELL-'):
            continue
        attempts = sorted(attempts, key=lambda record: record.get('attempt', 1))
        rows = [folded[(row, key[1], key[2])] for row in attempts[0].get('rows', ()) if (row, key[1], key[2]) in folded]
        if rows and settle_cell(attempts)['verdict'] != V.PASS and any(len(row.get('attempts', ())) > 1 for row in rows):
            attempts = attempts + [group_attempt(attempts, rows)]
        folded[key] = settle_cell(attempts)
    return [folded[key] for key in cells]


def load_attempts(run_dir):
    """The attempts a run has made so far (attempts.json; results.json of a run from before reruns)."""
    for name in ('attempts.json', 'results.json'):
        try:
            return json.loads((Path(run_dir) / name).read_text())
        except FileNotFoundError:
            continue
    raise SystemExit(f'{run_dir}: no results.json yet; a run is rerun only after it finished a cell')


def rerun_cells(attempts, tests):
    """[(Test, platform, copy)] of every plain cell of a run whose verdict is not PASS, as `run` orders them. A group's own
    record (its fixture, cleanup and leftovers) has no test to rerun: it follows its rows (fold, group_attempt)."""
    bad = [record for record in fold(attempts) if record['verdict'] != V.PASS and not record['id'].startswith('CELL-')]
    unknown = sorted({record['id'] for record in bad} - set(tests))
    if unknown:
        raise ValueError(f'no such test: {", ".join(unknown)}')
    return longest_first([(tests[record['id']], record['platform'], record['copy']) for record in bad])


def summarise(records):
    """{(id, platform): (verdict, passed, total, [non-pass records])}. Every copy must pass: no rerun clears a failure
    (see fold: a cell that ran again counts once, as V.settled says)."""
    groups = {}
    for record in fold(records):
        groups.setdefault((record['id'], record['platform']), []).append(record)
    return {key: (V.worst(r['verdict'] for r in group), sum(r['verdict'] == V.PASS for r in group), len(group),
                  [r for r in group if r['verdict'] != V.PASS])
            for key, group in sorted(groups.items())}


def failed_lines(record):
    """Every failed step on its own line: the reason above is cut off long before the last ones, cleanup's."""
    failed = record.get('failed_steps') or []
    if not failed:
        return []
    return [f'- failed steps ({len(failed)}):'] + [
        f'  - {item["step"]}: {" ".join(str(item["reason"]).split())[:300]}' for item in failed]


def attempt_lines(cells):
    """Every cell that ran more than once, each attempt on its own line."""
    again = [cell for cell in cells if len(cell.get('attempts', ())) > 1]
    lines = ['', '## Cells with more than one attempt'] if again else []
    for cell in sorted(again, key=lambda r: (r['id'], r['platform'], r['copy'])):
        lines.append(f'- {cell["id"]} {cell["platform"]} #{cell["copy"]}: {cell["verdict"]}')
        lines += [f'  - attempt {a["attempt"]}: {a["verdict"]} {a["step"]} {" ".join(a["reason"].split())[:200]} '
                  f'({a["directory"]})' for a in cell['attempts']]
    return lines


def write_report(run_dir, records, planned):
    """records: the attempts of every cell. results.json has one record per cell (fold); attempts.json every attempt, which
    is what `e2e rerun` starts from."""
    run_dir = Path(run_dir)
    (run_dir / 'attempts.json').write_text(json.dumps(records, indent=1, default=str) + '\n')
    attempts, records = records, fold(records)
    (run_dir / 'results.json').write_text(json.dumps(records, indent=1, default=str) + '\n')
    lines = [f'# Golden run {run_dir.name}', '', f'{len(records)}/{planned} cells finished.']
    shas = sorted({r.get('notes', {}).get('build_sha', '') for r in records} - {''})
    installs = sorted({r.get('notes', {}).get('install', '') for r in records} - {''})
    lines += [f'Build under test: {", ".join(shas) or "unknown"}', f'Install source: {", ".join(installs) or "build"}']
    unverified = sorted((r for r in records if r.get('console_unverified')),
                        key=lambda r: (r['id'], r['platform'], r['copy']))
    if unverified:
        lines += ['', f'**CONSOLE UNVERIFIED in {len(unverified)} cell(s) (E2E_CONSOLE_SKEW=record): not final '
                      'evidence.**']
        lines += [f'- {r["id"]} {r["platform"]} #{r["copy"]}: {" ".join(r["console_unverified"].split())[:300]}'
                  for r in unverified]
    lines += ['', '| Test | Platform | Verdict | Passed |', '|---|---|---|---|']
    marked = {(r['id'], r['platform']) for r in unverified}
    problems = []
    for (test_id, platform), (outcome, passed, total, bad) in summarise(records).items():
        said = f'{outcome} (console unverified)' if (test_id, platform) in marked else outcome
        lines.append(f'| {test_id} | {platform} | {said} | {passed}/{total} |')
        problems += bad
    lines += ['', '## Every cell that did not pass']
    for r in sorted(problems, key=lambda r: (r['id'], r['platform'], r['copy'])):
        lines += ['', f'### {r["id"]} {r["platform"]} #{r["copy"]}: {r["verdict"]}',
                  f'- step: {r.get("step", "")}', f'- reason: {r.get("reason", "")[:600]}',
                  *failed_lines(r),
                  f'- support refs: {", ".join(r.get("support_refs", [])) or "none seen"}',
                  f'- evidence: {r.get("directory", "")}']
    lines += attempt_lines(records)
    allowed = [(r, r['notes']['allowed_leftover']) for r in records if r.get('notes', {}).get('allowed_leftover')]
    if allowed:
        lines += ['', '## Allowed to stay after pb uninstall']
        lines += [f'- {r["id"]} {r["platform"]} #{r["copy"]}: {said}'
                  for r, said in sorted(allowed, key=lambda pair: (pair[0]['id'], pair[0]['platform'],
                                                                   pair[0]['copy']))]
    leftovers = [(r, item) for r in attempts for item in r.get('leftovers', [])]  # of every attempt
    if leftovers:
        lines += ['', '## Left behind (cleanup failed; remove by hand)']
        lines += [f'- {r["id"]} {r["platform"]} #{r["copy"]}: {item}' for r, item in leftovers]
    lines += spend_lines(attempts)
    (run_dir / 'report.md').write_text('\n'.join(lines) + '\n')


def combine_reports(run_dirs, out_dir):
    """One report of a golden run started in several shards (the first queues, then later shards for rows that landed
    after): every shard's results.json, written as one report in out_dir. Shards of different builds are refused, since one
    golden tests one build. Returns out_dir."""
    records, planned, builds = [], 0, set()
    for run_dir in run_dirs:
        path = Path(run_dir) / 'results.json'
        try:
            shard = json.loads(path.read_text())
        except (OSError, ValueError) as problem:
            raise SystemExit(f'{path}: no results ({type(problem).__name__}); a shard is folded in only after it ended')
        for record in shard:
            record.setdefault('notes', {})
            record['shard'] = Path(run_dir).name
        records += shard
        planned += len(shard)
        builds |= {r['notes'].get('build_sha', '') for r in shard} - {''}
    if len(builds) > 1:
        raise SystemExit(f'the shards tested different builds ({", ".join(sorted(builds))}): one golden tests one build')
    out = Path(out_dir)
    out.mkdir(parents=True, exist_ok=True)
    write_report(out, records, planned)
    shards = ', '.join(Path(run_dir).name for run_dir in run_dirs)
    report = out / 'report.md'
    report.write_text(report.read_text().replace('\n', f'\n\nShards: {shards}\n', 1))
    return str(out)
