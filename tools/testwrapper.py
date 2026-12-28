#!/usr/bin/env python3
"""`go test` with flaky-test handling, after Tailscale's cmd/testwrapper (BSD-3, Tailscale Inc. and AUTHORS).

  testwrapper.py [--save FILE] [--verbose] go test [go test arguments]

Runs the command with -json and prints what plain `go test` would print (tools/gotest-json.py). A test that fails runs
again ALONE, in its own package, up to MAX_RETRIES times and RETRY_BUDGET seconds (at least MIN_RETRIES; RETRY_TOTAL
seconds for all retries of the run), or stops once it fails identically MAX_EQUAL_FAILURES times. The run fails either way: the retry only tells a test that always fails from
one that fails sometimes. The second is FLAKY: named in the summary, written to $PB_FLAKY_DIR/flaky.jsonl
(tools/flaky_issues.py opens an issue per test from it) and shown as a GitHub warning. A data race is never retried: the run fails. Nothing else
is retried or excused: a build error, a package that fails without a failing test (TestMain, a race outside any test), a
panic or a timeout (the tests after it never ran), or output this script cannot account for, all fail the run as go test did.

--save appends every -json event, including the retries', to FILE (for tools/skip-audit.py). -v, -bench, -list and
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
import time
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
# Not repeated on the rerun: it selects its own test (keeping the caller's subtest selection, see rerun_pattern), runs it
# once with its own timeout, and must not overwrite the first run's profiles.
RERUN_DROPS = frozenset('run count failfast shuffle coverprofile cpuprofile memprofile blockprofile mutexprofile '
                        'trace outputdir bench list timeout'.split())
# Retry limits (Tailscale's testwrapper: maxRetries, minRetries, perTestBudget, maxRetryTime, perAttemptCap/Floor).
# The environment overrides them for the wrapper's own tests.
MAX_RETRIES = int(os.environ.get('PB_TESTWRAPPER_MAX_RETRIES', 10))
MIN_RETRIES = int(os.environ.get('PB_TESTWRAPPER_MIN_RETRIES', 2))
MAX_EQUAL_FAILURES = 3                                                # stop retrying after this many equal failures (including the first)
RETRY_BUDGET = float(os.environ.get('PB_TESTWRAPPER_BUDGET', 600))   # seconds of retrying one test
RETRY_TOTAL = float(os.environ.get('PB_TESTWRAPPER_TOTAL', 600))     # seconds of retrying in the whole run
ATTEMPT_FLOOR = 30                                                    # seconds: the least a retry's go test -timeout is, unless the caller's is smaller
OUTPUT_KEPT = 6000                                                    # characters of a flaky test's failing output kept
# Both lines mean a data race: the race detector's own report (a whole line, as Tailscale matches it, so a test printing captured
# race output does not count) and what testing says of the test.
RACE_MARKERS = ('WARNING: DATA RACE\n', 'race detected during execution of test')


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


def go_duration(text):
    """Seconds in a Go duration such as 15m or 1h30m; None when it is not one."""
    units = {'ns': 1e-9, 'us': 1e-6, 'µs': 1e-6, 'ms': 1e-3, 's': 1, 'm': 60, 'h': 3600}
    if text == '0':
        return 0
    parts = re.fullmatch(r'(?:\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h))+', text or '')
    return sum(float(n) * units[u] for n, u in re.findall(r'(\d+(?:\.\d+)?)(ns|us|µs|ms|s|m|h)', text)) if parts else None


TIMEOUT_FLAG = re.compile(r'^--?(?:test\.)?timeout(=|$)')


def caller_timeout(items, tail):
    """The smallest positive -timeout / -test.timeout the caller gave go test or the test binary, in seconds; None for none."""
    tokens = [token for name, args in items if name == 'timeout' for token in args] + tail
    found = []
    for index, token in enumerate(tokens):
        match = TIMEOUT_FLAG.match(token)
        if match:
            value = token[match.end():] if match.group(1) == '=' else (tokens[index + 1] if index + 1 < len(tokens) else '')
            seconds = go_duration(value)
            if seconds:  # 0 means no timeout
                found.append(seconds)
    return min(found) if found else None


def without_timeout(tail):
    """The test-binary arguments without a timeout of their own: a retry's -timeout must not be overridden by one placed after it."""
    kept, skip = [], False
    for token in tail:
        match = TIMEOUT_FLAG.match(token)
        if skip:
            skip = False
        elif match:
            skip = match.group(1) != '='
        else:
            kept.append(token)
    return kept


def attempt_timeout(first_seconds, limit=None):
    """The retry's -timeout: 1.5 x the first failure, at least ATTEMPT_FLOOR seconds, never more than the caller's own -timeout."""
    seconds = max(ATTEMPT_FLOOR, int(first_seconds * 1.5))
    return max(1, int(min(seconds, limit))) if limit else seconds


def split_run(pattern):
    """A -run pattern as go test reads it (testing/match.go splitRegexp): alternatives split by "|", each split into one
    regexp per test level by "/"; neither splits inside brackets or parentheses."""
    alternatives, levels, start, classes, parens, index = [], [], 0, 0, 0, 0
    while index < len(pattern):
        char = pattern[index]
        if char == '\\':
            index += 1
        elif char == '[':
            classes += 1
        elif char == ']':
            classes = max(0, classes - 1)
        elif char in '()' and not classes:
            parens += 1 if char == '(' else -1
        elif char in '/|' and not classes and not parens:
            levels.append(pattern[start:index])
            start = index + 1
            if char == '|':
                alternatives.append(levels)
                levels = []
        index += 1
    return alternatives + [levels + [pattern[start:]]]


def rerun_pattern(items, test):
    """The retry's -run: the failed top-level test, narrowed to the subtests the caller's -run selected in it. Without them
    the retry of an e2e shard would run every other shard's cells too."""
    only = f'^{re.escape(test)}$'
    selections = [tokens[1] if len(tokens) > 1 else tokens[0].partition('=')[2] for name, tokens in items if name == 'run']
    if not selections:
        return only
    below = [levels[1:] for levels in split_run(selections[-1]) if re.search(levels[0], test)]  # the last -run wins
    if not below or not all(below):  # an alternative without a "/" selects the whole test
        return only
    return '|'.join('/'.join([only] + levels) for levels in below)


def rerun_command(go_test, items, tail, package, test, timeout):
    flags = [token for name, tokens in items if name and name != 'json' and name not in RERUN_DROPS for token in tokens]
    return go_test + ['-json'] + flags + [f'-timeout={timeout}s', '-count=1', '-run', rerun_pattern(items, test), package] + tail


class Result:
    """What one go test run said, per top-level test and package."""

    def __init__(self):
        self.failed = {}      # package -> top-level tests with a fail event
        self.seconds = {}     # (package, top-level test) -> its first fail event's Elapsed
        self.output = {}      # (package, top-level test) -> the tail of its output while it runs
        self.failure = {}     # (package, top-level test) -> the output of its first failing run (the test may run again in the stream)
        self.raced = set()    # (package, top-level test) whose output has a data race; a package alone when no test is named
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
        if output.startswith(('panic: ', 'fatal error: ', 'signal: ', '*** Test killed')) or re.match(r'SIG[A-Z]+: ', output):  # a signal kills the binary: no rerun excuses it
            self.panicked.add(package)
        race = output == RACE_MARKERS[0] or RACE_MARKERS[1] in output
        if not test:
            if action == 'fail':
                self.failed_packages.add(package)
            if race:
                self.raced.add((package, None))
            return
        top = test.split('/', 1)[0]
        if output:
            self.output[(package, top)] = (self.output.get((package, top), '') + output)[-OUTPUT_KEPT:]
        if race:
            self.raced.add((package, top))
        if action == 'run':
            self.running.add((package, test))
        elif action in ('pass', 'fail', 'skip'):
            self.running.discard((package, test))
            if action == 'fail':
                self.failed.setdefault(package, set()).add(top)
                if test == top:  # a failing subtest finishes long before its test; the retry's timeout follows the test
                    self.seconds.setdefault((package, top), event.get('Elapsed') or 0)
            elif action == 'pass' and test == top:
                self.passed.add((package, top))
            if test == top:
                shown = self.output.pop((package, top), '')
                if action == 'fail':
                    self.failure.setdefault((package, top), shown)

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


def flaky_record(package, test, attempts, output):
    """One line for tools/flaky_issues.py in $PB_FLAKY_DIR/flaky.jsonl: what flaked, where, and the first failure's output."""
    directory = os.environ.get('PB_FLAKY_DIR')
    if not directory:
        return
    env = os.environ
    if env.get('CIRCLE_BUILD_URL'):
        url, commit = env['CIRCLE_BUILD_URL'], env.get('CIRCLE_SHA1', '')
    else:
        url = f"{env.get('GITHUB_SERVER_URL', '')}/{env.get('GITHUB_REPOSITORY', '')}/actions/runs/{env.get('GITHUB_RUN_ID', '')}"
        commit = env.get('GITHUB_SHA', '')
    os.makedirs(directory, exist_ok=True)
    with open(os.path.join(directory, 'flaky.jsonl'), 'a', encoding='utf-8') as out:
        out.write(json.dumps({'test': f'{package}.{test}', 'package': package, 'attempts': attempts, 'output': output,
                              'url': url, 'commit': commit}) + '\n')


def failure_key(output):
    """Tail of a failing run's output without timestamps or durations, so repeated identical failures compare equal."""
    tail = '\n'.join(output.strip().splitlines()[-20:])
    text = re.sub(r'\b\d{4}[/-]\d{2}[/-]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?\b', '', tail)
    return re.sub(r'\(\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h)\)', '()', text)


def retry(go_test, items, tail, package, test, first, verbose, saved, deadline):
    """Runs one failed test alone until it passes or a limit is hit: (attempts, passed)."""
    timeout, spent, attempts = attempt_timeout(first.seconds.get((package, test), 0), caller_timeout(items, tail)), 0.0, 0
    last = failure_key(first.failure.get((package, test), ''))
    equal = 1 if last else 0
    tail = without_timeout(tail)
    while attempts < MAX_RETRIES and (attempts < MIN_RETRIES or spent < RETRY_BUDGET):
        remaining = int(deadline - time.monotonic())
        if remaining < 1:
            print(f'testwrapper: not retrying {package}.{test} again: the run\'s retry time is used up', flush=True)
            break
        this = min(timeout, remaining)  # a long first failure still gets a retry, cut off when the run's retry time ends
        attempts += 1
        start = time.monotonic()
        print(f'\ntestwrapper: retry {attempts} of {package}.{test}', flush=True)
        again = run(rerun_command(go_test, items, tail, package, test, this), gotest_json.Printer(verbose), saved)
        spent += time.monotonic() - start
        # The retry as a whole must be good: a test that "passed" next to a crash or a TestMain failure did not.
        if (package, test) in again.passed and again.exit == 0 and not again.failed and not again.failed_packages and not again.build_failed:
            return attempts, True
        if any(raced == package for raced, _ in again.raced):
            break  # a race in a retry ends it too
        key = failure_key(again.failure.get((package, test), ''))
        if key and key == last:
            equal += 1
            if equal >= MAX_EQUAL_FAILURES:
                break
        else:
            last, equal = key, (1 if key else 0)
    return attempts, False


def execute(go_test, arguments, verbose, saved):
    items, tail = parse(arguments)
    items = [(name, tokens) for name, tokens in items if name != 'json']
    command = go_test + ['-json'] + [token for _, tokens in items for token in tokens] + tail
    first = run(command, gotest_json.Printer(verbose), saved)
    if first.exit == 0 and not first.failed and not first.failed_packages and not first.build_failed:
        return 0

    lines = []
    if first.build_failed:
        lines.append('FAILED: a package did not build (not retried)')
    for package, why in sorted(first.broken.items(), key=lambda item: str(item[0])):
        lines.append(f'FAILED: {package}: {why} (not retried)')
    if not first.failed and not first.broken and not first.build_failed:
        lines.append(f'FAILED: go test exited {first.exit} without a failing test (not retried)')
    deadline = time.monotonic() + RETRY_TOTAL
    for package, tests in sorted(first.failed.items(), key=lambda item: str(item[0])):
        for test in sorted(tests):
            name = f'{package}.{test}'
            if package in first.broken:
                lines.append(f'FAILED: {name}')
            elif any(raced == package for raced, _ in first.raced):  # a race is often credited to another test of the package
                lines.append(f'FAILED: {name}: data race (never retried)')
            else:
                attempts, passed = retry(go_test, items, tail, package, test, first, verbose, saved, deadline)
                if passed:
                    lines.append(f'FLAKY: {name} (failed, passed on retry {attempts})')
                    flaky_record(package, test, attempts, first.failure.get((package, test), ''))
                else:
                    lines.append(f'FAILED: {name} (failed, and failed or did not run on {attempts} retries)')

    lines.append('testwrapper: FAIL')
    report(lines)
    return first.exit if first.exit > 0 else 1


def main():
    # Windows consoles default to a legacy code page; test output is UTF-8.
    sys.stdout.reconfigure(encoding='utf-8', errors='replace')
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--save')
    parser.add_argument('--verbose', action='store_true')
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
    verbose = args.verbose or bool(names & {'v', 'bench', 'list'})
    saved = None
    if args.save:
        os.makedirs(os.path.dirname(os.path.abspath(args.save)), exist_ok=True)
        saved = open(args.save, 'a', encoding='utf-8')
    try:
        sys.exit(execute(go_test, arguments, verbose, saved))
    finally:
        if saved:
            saved.close()


if __name__ == '__main__':
    main()
