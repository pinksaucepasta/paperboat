#!/usr/bin/env python3
"""`go test` with flaky-test handling, after Tailscale's cmd/testwrapper.

  testwrapper.py [--save FILE] [--verbose] [--flaky-list FILE] go test [go test arguments]

Runs the command with -json and prints what plain `go test` would print (tools/gotest-json.py). When tests fail, only
those tests run once more, in their own packages. The run still FAILS unless every test that then passed is listed in
tools/flaky-tests.txt; a test that fails twice always fails the run, listed or not. Every such test is named in a
"FLAKY:" or "FAILED TWICE:" summary line. Nothing else is retried or excused: a build error, a package that fails
without a failing test (TestMain, a race outside any test), a panic or a timeout (the tests after it never ran), or
output this script cannot account for, all fail the run as go test did.

--save appends every -json event, including the rerun's, to FILE (for tools/skip-audit.py). -v, -bench, -list and
--verbose print all output. -c and -fuzz run go test unchanged (a fuzz failure writes its input to testdata; there is
nothing to rerun). Run it from the directory go test would run in.
"""
import argparse
import importlib.util
import json
import os
import re
import subprocess
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
# cli-root-tests.sh runs this under sudo: a root-owned __pycache__ in the tree would break the next sync or checkout.
sys.dont_write_bytecode = True
spec = importlib.util.spec_from_file_location('gotest_json', HERE / 'gotest-json.py')
gotest_json = importlib.util.module_from_spec(spec)
spec.loader.exec_module(gotest_json)

# go test and build flags that take no value; every other flag written without "=" takes the next argument.
BOOLEAN_FLAGS = frozenset('a asan benchmem buildvcs c cover failfast fullpath i json linkshared modcacherw msan n race '
                          'short trimpath v work x'.split())
# Not repeated on the rerun: it selects its own tests, runs them once, and must not overwrite the first run's profiles.
RERUN_DROPS = frozenset('run count failfast shuffle coverprofile cpuprofile memprofile blockprofile mutexprofile '
                        'trace outputdir bench list'.split())


def parse(arguments):
    """Split `go test` arguments into [(flag name or None for a package, the argument tokens)] and the -args tail."""
    items, index = [], 0
    while index < len(arguments):
        token = arguments[index]
        if token in ('-args', '--args'):
            return items, arguments[index:]
        if not token.startswith('-'):
            items.append((None, [token]))
            index += 1
            continue
        name, equals, _ = token.lstrip('-').partition('=')
        name = name.removeprefix('test.')
        width = 1 if equals or name in BOOLEAN_FLAGS else 2
        items.append((name, arguments[index:index + width]))
        index += width
    return items, []


def rerun_command(go_test, items, tail, package, tests):
    flags = [token for name, tokens in items if name and name != 'json' and name not in RERUN_DROPS for token in tokens]
    pattern = '^(' + '|'.join(re.escape(test) for test in sorted(tests)) + ')$'
    return go_test + ['-json'] + flags + ['-count=1', '-run', pattern, package] + tail


def read_flaky_list(path):
    """Lines of `<import path>.<TestName> <issue or reason>`; the reason is required."""
    listed = {}
    if not path.exists():
        return listed
    for number, line in enumerate(path.read_text(encoding='utf-8').splitlines(), 1):
        line = line.strip()
        if not line or line.startswith('#'):
            continue
        name, _, reason = line.partition(' ')
        if not reason.strip() or not re.search(r'\.(Test|Fuzz|Example)[^./]*$', name):
            sys.exit(f'testwrapper: {path}:{number}: want "<import path>.<TestName> <issue or reason>"')
        listed[name] = reason.strip()
    return listed


class Result:
    """What one go test run said, per top-level test and package."""

    def __init__(self):
        self.failed = {}      # package -> top-level tests with a fail event
        self.passed = set()   # (package, top-level test) with a pass event
        self.running = set()  # (package, test or subtest) started and not finished
        self.broken = {}      # package -> why its failure is more than its failing tests
        self.failed_packages = set()
        self.build_failed = False
        self.panicked = set()
        self.exit = 0

    def add(self, event):
        action, package, test = event.get('Action'), event.get('Package'), event.get('Test')
        output = event.get('Output', '')
        if action == 'build-fail' or event.get('FailedBuild'):
            self.build_failed = True
        if output.startswith(('panic: ', 'fatal error: ')):
            self.panicked.add(package)
        if not test:
            if action == 'fail':
                self.failed_packages.add(package)
            return
        if action == 'run':
            self.running.add((package, test))
        elif action in ('pass', 'fail', 'skip'):
            self.running.discard((package, test))
            top = test.split('/', 1)[0]
            if action == 'fail':
                self.failed.setdefault(package, set()).add(top)
            elif action == 'pass' and test == top:
                self.passed.add((package, top))

    def finish(self):
        for package in self.failed_packages:
            if package in self.panicked:
                self.broken[package] = 'panic'
            elif any(running == package for running, _ in self.running):
                self.broken[package] = 'crash or timeout with tests unfinished'
            elif package not in self.failed:
                self.broken[package] = 'failed without a failing test'


def run(command, printer, saved):
    result = Result()
    process = subprocess.Popen(command, stdout=subprocess.PIPE, encoding='utf-8', errors='replace')
    for line in process.stdout:
        if saved:
            saved.write(line)
        try:
            event = json.loads(line)
        except ValueError:
            event = None
        if isinstance(event, dict):
            result.add(event)
            printer.event(event)
        else:
            sys.stdout.write(line)  # build errors and other non-JSON output pass through
            sys.stdout.flush()
    result.exit = process.wait()
    result.finish()
    return result


def report(lines):
    if not lines:
        return
    print('\n'.join(['', '=== testwrapper summary ==='] + lines), flush=True)
    summary = os.environ.get('GITHUB_STEP_SUMMARY')
    if summary:
        with open(summary, 'a', encoding='utf-8') as out:
            out.write('```\n' + '\n'.join(lines) + '\n```\n')
    if os.environ.get('GITHUB_ACTIONS') == 'true':
        for line in lines:
            if line.startswith('FLAKY: '):
                print(f'::warning title=Flaky test::{line}', flush=True)


def execute(go_test, arguments, listed, printer_verbose, saved):
    items, tail = parse(arguments)
    items = [(name, tokens) for name, tokens in items if name != 'json']
    printer = gotest_json.Printer(printer_verbose)
    command = go_test + ['-json'] + [token for _, tokens in items for token in tokens] + tail
    first = run(command, printer, saved)
    if first.exit == 0 and not first.failed and not first.failed_packages and not first.build_failed:
        return 0

    lines, clean = [], not first.build_failed
    if first.build_failed:
        lines.append('FAILED: a package did not build (not retried)')
    for package, why in sorted(first.broken.items(), key=lambda item: str(item[0])):
        clean = False
        lines.append(f'FAILED: {package}: {why} (not retried)')
    retry = {package: tests for package, tests in first.failed.items() if package not in first.broken}
    if not retry and not first.broken and not first.build_failed:
        clean = False
        lines.append(f'FAILED: go test exited {first.exit} without a failing test (not retried)')
    for package, tests in sorted(first.failed.items()):
        if package in first.broken:
            lines.extend(f'FAILED: {package}.{test}' for test in sorted(tests))

    for package, tests in sorted(retry.items()):
        print(f'\ntestwrapper: rerunning once in {package}: {" ".join(sorted(tests))}', flush=True)
        again = run(rerun_command(go_test, items, tail, package, tests), gotest_json.Printer(printer_verbose), saved)
        # The rerun as a whole must be good: a test that "passed" next to a crash or a TestMain failure did not.
        rerun_ok = again.exit == 0 and not again.failed and not again.failed_packages and not again.build_failed
        for test in sorted(tests):
            name = f'{package}.{test}'
            if (package, test) not in again.passed or test in again.failed.get(package, ()):
                clean = False
                lines.append(f'FAILED TWICE: {name}' if test in again.failed.get(package, ()) else
                             f'FAILED: {name} (it did not pass on the rerun)')
            elif name in listed:
                lines.append(f'FLAKY: {name} (failed, passed on rerun; listed: {listed[name]})')
            else:
                clean = False
                lines.append(f'FLAKY: {name} (failed, passed on rerun; NOT in tools/flaky-tests.txt, so the run fails)')
        if not rerun_ok:
            clean = False
            if not again.failed:
                lines.append(f'FAILED: {package}: the rerun failed outside its tests (exit {again.exit})')

    lines.append('testwrapper: every failure was a listed flaky test that passed on rerun: PASS' if clean else
                 'testwrapper: FAIL')
    report(lines)
    return 0 if clean else (first.exit if first.exit > 0 else 1)


def main():
    # Windows consoles default to a legacy code page; test output is UTF-8.
    sys.stdout.reconfigure(encoding='utf-8', errors='replace')
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--save')
    parser.add_argument('--verbose', action='store_true')
    parser.add_argument('--flaky-list', type=Path, default=HERE / 'flaky-tests.txt')
    parser.add_argument('command', nargs=argparse.REMAINDER)
    args = parser.parse_args()
    command = args.command[1:] if args.command[:1] == ['--'] else args.command
    if len(command) < 2 or command[1] != 'test':
        parser.error('want: go test [arguments]')
    go_test, arguments = command[:2], command[2:]
    items, _ = parse(arguments)
    names = {name for name, _ in items}
    if names & {'c', 'fuzz'}:
        sys.stdout.flush()
        sys.exit(subprocess.run(command).returncode)
    listed = read_flaky_list(args.flaky_list)
    verbose = args.verbose or bool(names & {'v', 'bench', 'list'})
    saved = None
    if args.save:
        os.makedirs(os.path.dirname(os.path.abspath(args.save)), exist_ok=True)
        saved = open(args.save, 'a', encoding='utf-8')
    try:
        sys.exit(execute(go_test, arguments, listed, verbose, saved))
    finally:
        if saved:
            saved.close()


if __name__ == '__main__':
    main()
