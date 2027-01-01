#!/usr/bin/env python3
"""Read `go test -json` on stdin, save every event to --save, and print what plain `go test` would print.

Prints each failing test's output and the package result lines; with --verbose (a narrowed -run) it prints
everything, as `go test -v` does, so `--- PASS: TestName` lines stay in the CI log. The saved events feed
tools/ci/skip_audit.py. Exit status is go test's: use `set -o pipefail`.
"""
import argparse
import json
import os
import sys


class Printer:
    """Prints -json events as plain `go test` would (tools/ci/testwrapper.py uses it too)."""

    def __init__(self, verbose=False):
        self.verbose = verbose
        self.buffers = {}

    def event(self, event):
        output, test = event.get('Output', ''), event.get('Test')
        if not test:
            if event.get('Action') == 'fail':
                # A timeout or crash ends the package without a fail event for the running test: print the
                # output of every unfinished test, or the cause (the panic and its stack) would be hidden.
                for key in [key for key in self.buffers if key[0] == event.get('Package')]:
                    sys.stdout.write(''.join(self.buffers.pop(key)))
            sys.stdout.write(output)  # package lines: ok, FAIL, panics outside a test
        elif self.verbose:
            sys.stdout.write(output)
        else:
            key = (event.get('Package'), test)
            self.buffers.setdefault(key, []).append(output)
            if event.get('Action') == 'fail':
                sys.stdout.write(''.join(self.buffers.pop(key)))
            elif event.get('Action') in ('pass', 'skip'):
                self.buffers.pop(key, None)
        sys.stdout.flush()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--save', required=True)
    parser.add_argument('--verbose', action='store_true')
    args = parser.parse_args()
    printer = Printer(args.verbose)
    # A step that runs after an earlier failure can be the first writer: create the events directory here.
    os.makedirs(os.path.dirname(os.path.abspath(args.save)), exist_ok=True)
    with open(args.save, 'a') as saved:
        for line in sys.stdin:
            saved.write(line)
            try:
                event = json.loads(line)
            except ValueError:
                sys.stdout.write(line)  # build errors and other non-JSON output pass through
                continue
            printer.event(event)


if __name__ == '__main__':
    main()
