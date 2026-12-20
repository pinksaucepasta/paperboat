"""python3 -m e2e list | run | report | triage | cell

run    plan cells, build pb once from origin/main, run the cells in parallel, report N/copies
rerun  the cells of a run that did not pass, again: same run, same copies, own attempt-N directories
triage group a run's failures by signature into triage.md/triage.json (also run automatically at the end of run/rerun)
cell   one cell (what `run` starts for each)
"""
import argparse
import contextlib
import json
import os
from pathlib import Path
import sys
import time

from e2e.core import meta, plan as plans, platforms as P, runner, verdict as V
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


# the reboot hosts one cell of a reboot row holds, by its platform: a Linux cell reboots one of its two Linux hosts; a
# macOS or Windows cell has a Linux peer (rebooted) and the machine under test (a Windows reboot host; no Mac is one)
REBOOT_HOSTS = {P.LINUX: {'linuxpool': 2}, P.WINDOWS: {'linuxpool': 1, 'winpool': 1}, P.MACOS: {'linuxpool': 1}}


def azure_names(cells, named):
    """The Azure VMs a run holds: the named ones, plus as many reboot hosts of each pool as its planned reboot cells
    (G-47) hold at once (every copy at the same time)."""
    from e2e.fixtures import pool
    want = {}
    for test, platform, _ in flat(cells):
        if plans.ROWS.get(test.id) and plans.ROWS[test.id].reboot:
            for pool_name, count in REBOOT_HOSTS.get(platform, {'linuxpool': 2}).items():
                want[pool_name] = want.get(pool_name, 0) + count
    hosts = [name for pool_name, count in want.items() for name in pool.reboot_hosts(pool_name)[:count]]
    return list(dict.fromkeys([*named, *hosts]))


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
    running.add_argument('--preclaim', action='store_true',
                         help='claim the hosts the first --jobs cells need before the first cell starts (a warm pool)')
    running.add_argument('--build', default='', help='an existing build manifest for the current origin/main')
    running.add_argument('--break', dest='broken', default='', help='G-12:switch[,G-13:switch]: prove it can fail')
    running.add_argument('--container-install', choices=('build', 'published'), default='build',
                         help='build: copy the build under test into the stock image; published: the curl one-liner')
    running.add_argument('--azure', default='',
                         help='Azure VMs to start for the run and deallocate after it (comma separated); the reboot hosts '
                              'are added when a planned row reboots its hosts (G-47)')
    again = commands.add_parser('rerun', help='run the cells of a run that did not pass again, under the same run')
    again.add_argument('run', help='the run id (under $E2E_RUNS) or its directory')
    again.add_argument('--jobs', type=int, default=8)
    again.add_argument('--azure', default='', help='as for run')
    again.add_argument('--container-install', choices=('build', 'published'), default='build')
    azuring = commands.add_parser('azure', help='status, start or deallocate our Azure VMs (fixtures/azure.py)')
    azuring.add_argument('action', choices=('status', 'start', 'stop'))
    azuring.add_argument('names', nargs='*')
    azuring.add_argument('--run-dir', default='', help='stop: the VMs a run started and did not deallocate (azure.json)')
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
    planning.add_argument('--jobs', default='', help='comma separated: one more wall time for each, that many cells at once')
    planning.add_argument('--limit', type=int, default=30, help='minutes a cell may take; longer groups are split (0: never)')
    planning.add_argument('--browser-hosts', type=int, default=0, help='browser runner hosts at once (default 24)')
    for name in ('linux', 'macos', 'windows', 'web', 'containers'):
        planning.add_argument(f'--jobs-{name}', type=int, default=0,
                              help=f'cells of the {name} queue at once (any of these gives one more estimate)')
    planning.add_argument('--modal', action='store_true',
                          help='the packed cells\' machines are Modal sandboxes (one each, E2E_MODAL_SLOTS at once)')
    planning.add_argument('--runs', default='', help='run dirs with a results.json to take durations from (comma separated)')
    warming = commands.add_parser('warm', help='claim hosts as `run --preclaim` does, hold them, free them (no cells)')
    warming.add_argument('wanted', help='pool=count,...: linuxpool=3,winpool=1,macpool=1')
    warming.add_argument('--hold', type=int, default=60, help='seconds to hold them before freeing')
    warming.add_argument('--run-dir', default='')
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
    if args.command == 'azure':
        from e2e.fixtures import azure
        return azure.main(args.action, args.names, args.run_dir)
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

    if args.command == 'warm':
        from e2e.fixtures import warm
        wanted = {name: int(count) for name, _, count in (pair.partition('=') for pair in split(args.wanted))}
        path = Path(args.run_dir or Path.home() / 'e2e-runs' / f'warm-{int(time.time())}') / 'warm.json'
        started = time.time()
        with warm.held(path, wanted, plans.LIMIT + 900, f'{warm.OWNER}{path.parent.name}') as claims:
            print(f'warm pool: {[claim.name for claim in claims]} claimed in {time.time() - started:.0f} s', flush=True)
            time.sleep(args.hold)
        print('warm pool: released', flush=True)
        return 0

    if args.command == 'plan':
        select = (split(args.tests) or None, split(args.platforms) or None, args.copies)
        plans.MODAL = args.modal
        plans.BROWSER_HOSTS = args.browser_hosts or plans.BROWSER_HOSTS
        limit = args.limit * 60
        groups, own = plans.group_cells(tests, *select, containers=plans.packs(), limit=limit)
        by = {name: getattr(args, f'jobs_{name}') for name in ('linux', 'macos', 'windows', 'web', 'containers')
              if getattr(args, f'jobs_{name}')}
        jobs, roots = tuple(int(n) for n in split(args.jobs)), split(args.runs) or None
        print(plans.render(groups, own, jobs, roots, by or None))
        return 0
    from e2e.core import config
    try:
        config.egress_echo_url()  # sign-ups are paced per egress address: no echo URL, no run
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
    from e2e.fixtures import azure, poolwatch, warm
    wanted = plans.wave(cells, args.jobs) if getattr(args, 'preclaim', False) else {}
    if wanted:
        print(f'warm pool: claiming {wanted}', flush=True)
    vms = azure_names(cells, split(args.azure))
    from e2e.core import group
    from e2e.fixtures import durations
    left, sizes, table = list(cells), plans.pool_sizes(), plans.measured()
    lease = {id(cell): group.group_lease(cell.tests, cell.platform, durations.load()) if isinstance(cell, plans.Group)
             else durations.lease_need(cell[0], cell[1]) for cell in cells}

    def needed():  # what the cells still to finish hold at once, at most what each pool can hold
        return {name: min(count, sizes.get(plans.POOL_KEYS.get(name, ''), count))
                for name, count in plans.wave(list(left), args.jobs, table).items()}

    def remaining():  # how long the cells still to finish take by the plan: a GitHub runner is started for that
        cells_left = list(left)
        return plans.simulate(plans.first_costs(cells_left, len(cells_left), table), {'total': args.jobs})['wall']
    with azure.held(vms, lambda text: print(text, flush=True), run_dir / 'azure.json'), \
            poolwatch.Starter(run_dir / 'started', needed, lambda: max((lease[id(cell)] for cell in list(left)), default=0),
                              lambda text: print(text, flush=True), remaining), \
            (warm.held(run_dir / 'warm.json', wanted, plans.LIMIT + 900, f'{warm.OWNER}{run_id}') if wanted
             else contextlib.nullcontext()) as claims:
        if claims and plans.wants_browser(cells, args.jobs):
            warm.prewarm(claims, lambda text: print(text, flush=True))  # before the first cell: none pays a cold Playwright install
        records = runner.run(run_dir, run_id, cells, args.jobs, broken, broken_env=build.broken_env, left=left,
                             dev_env=build.dev_env, limits={key: sizes[key] for key in ('macos', 'windows')},
                             **({'previous': previous} if previous else {}))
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
