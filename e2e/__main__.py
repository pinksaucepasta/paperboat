"""python3 -m e2e list | run | report | triage | cell

run    plan cells, build pb once from origin/main, run the cells in parallel, report N/copies
rerun  the cells of a run that did not pass, again: same run, same copies, own attempt-N directories
triage group a run's failures by signature into triage.md/triage.json (also run automatically at the end of run/rerun)
cell   one cell (what `run` starts for each)
"""
import argparse
import json
import os
from pathlib import Path
import sys
import time

from e2e.core import machines, meta, plan as plans, platforms as P, runner, verdict as V
from e2e.core.cell import run_cell


def split(text):
    return [part for part in (text or '').split(',') if part]


def flat(cells):
    """[(Test, platform, copy)] of every row in the cells, a grouped cell's rows included."""
    return [item for cell in cells for item in
            ([(test, cell.platform, cell.copy) for test in cell.tests] if isinstance(cell, plans.Group) else [cell])]


def build_platforms(cells):
    """The platforms pb is needed for. A web row that pairs a machine pairs a Linux one."""
    cells = flat(cells)
    platforms = {platform for _, platform, _ in cells}
    if any(platform == P.WEB and any(need.startswith('devices') for need in test.needs) for test, platform, _ in cells):
        platforms.add(P.LINUX)
    return sorted(platforms)


def main(argv=None):
    parser = argparse.ArgumentParser(prog='e2e', description=__doc__, formatter_class=argparse.RawTextHelpFormatter)
    commands = parser.add_subparsers(dest='command', required=True)
    listing = commands.add_parser('list')
    listing.add_argument('--json', action='store_true')
    running = commands.add_parser('run')
    running.add_argument('--tests', default='', help='comma separated ids; default all')
    running.add_argument('--platforms', default='', help='comma separated; default every platform a test claims')
    running.add_argument('--copies', type=int, default=3)
    running.add_argument('--jobs', type=int, default=8)
    running.add_argument('--run-dir', default='')
    running.add_argument('--grouped', action='store_true',
                         help='one cell per platform and copy for the rows core/plan.py says can share a fixture')
    running.add_argument('--build', default='', help='an existing build manifest for the current origin/main')
    running.add_argument('--break', dest='broken', default='', help='G-12:switch[,G-13:switch]: prove it can fail')
    running.add_argument('--container-install', choices=('build', 'published'), default='build',
                         help='build: copy the build under test into the stock image; published: the curl one-liner')
    again = commands.add_parser('rerun', help='run the cells of a run that did not pass again, under the same run')
    again.add_argument('run', help='the run id (under $E2E_RUNS) or its directory')
    again.add_argument('--jobs', type=int, default=8)
    again.add_argument('--container-install', choices=('build', 'published'), default='build')
    triaging = commands.add_parser('triage', help='group a run\'s failures by signature into triage.md/triage.json')
    triaging.add_argument('run', help='the run id (under $E2E_RUNS) or its directory')
    triaging.add_argument('--out', default='', help='where triage.md/triage.json go (default the run directory)')
    reporting = commands.add_parser('report')
    reporting.add_argument('run_dir')
    reporting.add_argument('more', nargs='*', help='later shards of the same golden run (same build): one report of all')
    reporting.add_argument('--out', default='', help='where the combined report goes (default <run_dir>/combined)')
    planning = commands.add_parser('plan', help='cells, rows, hosts and estimated time of a grouped run, against today')
    planning.add_argument('--tests', default='')
    planning.add_argument('--platforms', default='')
    planning.add_argument('--copies', type=int, default=3)
    planning.add_argument('--limit', type=int, default=30, help='minutes a cell may take; longer groups are split (0: never)')
    grouped = commands.add_parser('group')
    grouped.add_argument('name')
    grouped.add_argument('platform')
    grouped.add_argument('copy', type=int)
    grouped.add_argument('--rows', required=True)
    grouped.add_argument('--run-id', required=True)
    grouped.add_argument('--run-dir', required=True)
    grouped.add_argument('--directory', required=True)
    grouped.add_argument('--break', dest='broken', default='')
    one = commands.add_parser('cell')
    one.add_argument('test_id')
    one.add_argument('platform')
    one.add_argument('copy', type=int)
    one.add_argument('--run-id', required=True)
    one.add_argument('--directory', required=True)
    one.add_argument('--break', dest='broken', default='')
    args = parser.parse_args(argv)

    if args.command == 'cell':
        return run_cell(args.test_id, args.platform, args.copy, args.run_id, args.directory, args.broken)
    if args.command == 'group':
        from e2e.core import group
        return group.run_group(args.name, args.platform, args.copy, args.run_id, args.run_dir, args.directory, split(args.rows),
                               dict(pair.split(':', 1) for pair in split(args.broken)))
    if args.command == 'triage':
        from e2e.core import triage
        return triage.run(args.run, args.out)
    if args.command == 'report':
        if not args.more:
            print((Path(args.run_dir) / 'report.md').read_text(), end='')
            return 0
        out = runner.combine_reports([args.run_dir, *args.more], args.out or str(Path(args.run_dir) / 'combined'))
        print((Path(out) / 'report.md').read_text(), end='')
        return 0
    tests = meta.collect()
    if args.command == 'list':
        proofs = meta.proofs()
        if args.json:
            print(json.dumps([tests[key].export(proofs) for key in sorted(tests)], indent=1))
        else:
            for key in sorted(tests):
                test = tests[key]
                proof = 'pending' if test.proof_pending else len(proofs.get(key, []))
                print(f'{key} {",".join(test.platforms):44} {test.timeout:>5}s proof={proof} {test.title}')
            missing = [test_id for test_id in meta.IDS if test_id not in tests]
            print(f'{len(tests)}/{len(meta.IDS)} tests' + (f'; missing {", ".join(missing)}' if missing else ''))
        return 0

    if args.command == 'plan':
        select = (split(args.tests) or None, split(args.platforms) or None, args.copies)
        print(plans.render(*plans.group_cells(tests, *select, limit=args.limit * 60)))
        return 0
    from e2e.core import config
    try:
        config.egress_echo_url()  # sign-ups are paced per egress address: no echo URL, no run
        machines.read()  # no machine list, no run
    except V.SetupError as problem:
        parser.error(str(problem))
    os.environ['E2E_CONTAINER_INSTALL'] = args.container_install
    if args.command == 'rerun':
        return rerun(parser, tests, args)
    broken = dict(pair.split(':', 1) for pair in split(args.broken))
    select = (split(args.tests) or None, split(args.platforms) or None, args.copies)
    cells = runner.plan_grouped(tests, *select) if args.grouped else runner.plan(tests, *select)
    for test_id, name in broken.items():
        if name not in tests[test_id].breaks:
            parser.error(f'{test_id} has no sabotage switch {name!r}; it has {", ".join(tests[test_id].breaks)}')
    run_id = time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()) + f'-{os.getpid()}'
    run_dir = Path(args.run_dir or Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs')) / run_id).resolve()
    if any((run_dir / name).exists() for name in ('attempts.json', 'results.json')):  # a second run here would overwrite the first's records and logs
        parser.error(f'{run_dir} already holds a run: `e2e rerun {run_dir.name}` runs its cells that did not pass again')
    run_dir.mkdir(parents=True, exist_ok=True)
    os.environ['E2E_RUN_DIR'] = str(run_dir)  # the build claims a machine too: the same locks as the cells (claims.py)
    from e2e.fixtures import build
    manifest = build.ensure(run_dir, build_platforms(cells), args.build or None)
    return run_cells(cells, run_id, run_dir, manifest, args, broken)


def rerun(parser, tests, args):
    """The cells of a run that did not pass, again, as the next attempt of the same cell: same run, same copy number, own
    `attempt-N` directory (nothing of an earlier attempt is touched), against the build the run tested."""
    root = Path(os.environ.get('E2E_RUNS', Path.home() / 'e2e-runs'))
    run_dir = (Path(args.run) if Path(args.run).is_dir() else root / args.run).resolve()
    previous = runner.load_attempts(run_dir)
    if any(record.get('sabotage') for record in previous):
        parser.error('a sabotage run (--break) is not rerun: the rerun would not be sabotaged')
    try:
        cells = runner.rerun_cells(previous, tests)
    except ValueError as problem:
        parser.error(str(problem))
    if not cells:
        print(f'{run_dir.name}: every cell passed, nothing to rerun')
        return 0
    shas = sorted({r.get('notes', {}).get('build_sha', '') for r in previous} - {''})
    if len(shas) == 1:
        os.environ.setdefault('E2E_BUILD_SHA', shas[0])  # the build the run tested, not whatever main is now
    os.environ['E2E_RUN_DIR'] = str(run_dir)
    from e2e.fixtures import build
    manifest = build.ensure(run_dir, build_platforms(cells), None)
    commit = json.loads(Path(manifest).read_text())['commit']
    if shas and not any(commit.startswith(sha) or sha.startswith(commit) for sha in shas):
        parser.error(f'the run tested {", ".join(shas)} but this rerun would test {commit}; set E2E_BUILD_SHA to the first')
    return run_cells(cells, str((previous[0].get('run') or run_dir.name)), run_dir, manifest, args, {}, previous)


def run_cells(cells, run_id, run_dir, manifest, args, broken, previous=()):
    """Start the cells (a run's, or a rerun's) and report. -> exit code: the worst verdict of the cells, as settled."""
    from e2e.fixtures import build
    os.environ['E2E_BUILD'] = str(manifest)
    os.environ.pop('E2E_BUILD_BROKEN', None)  # never one inherited from another run
    if any('broken-candidate' in test.needs for test, _, _ in flat(cells)):
        build.start_broken(manifest)  # in the background: cells that do not need them start at once
    if any('dev-build' in test.needs for test, _, _ in flat(cells)):
        build.start_dev(manifest)  # G-64's custom machine: a dev build of the same commit, also in the background
    print(f'run {run_id}: {len(cells)} cells ({len(flat(cells))} rows), {args.jobs} at a time, evidence under {run_dir}', flush=True)
    listed = machines.read().values()
    limits = {name: max(1, sum(machine.platform == name for machine in listed)) for name in (P.MACOS, P.WINDOWS)}
    records = runner.run(run_dir, run_id, cells, args.jobs, broken, broken_env=build.broken_env, dev_env=build.dev_env,
                         limits=limits, **({'previous': previous} if previous else {}))
    print((run_dir / 'report.md').read_text(), end='')
    code = V.EXIT[V.worst(record['verdict'] for record in runner.fold(records))]
    try:  # triage groups the failures; it never changes a verdict or the exit code
        from e2e.core import triage
        triage.write_triage(run_dir)
    except Exception as problem:
        print(f'triage failed: {type(problem).__name__}: {problem}', flush=True)
    return code


if __name__ == '__main__':
    sys.exit(main())
