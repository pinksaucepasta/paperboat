#!/usr/bin/env python3
"""Runs a command with the settings of a CircleCI run that was started by hand (.circleci/continue.yml, parameter `options`).

usage: OPTIONS="RUN='^TestX$' PACKAGES='./a ./b'" tools/ci/options.py COMMAND [ARG...]

OPTIONS is NAME=value words quoted as for a shell (jq's @sh, Python's shlex.quote); nothing in it is ever executed.
An empty OPTIONS runs the command as it is. A name outside the list or a value that cannot be meant stops the job.
"""
import os
import re
import shlex
import sys

NUMBER = r"[1-9][0-9]*"
ALLOWED = {
    "RUN": r"(?s).+",
    "COUNT": NUMBER,
    "PACKAGES": r"[^-\s]\S*(\s+[^-\s]\S*)*",  # words of `go test`, none of which may be a flag
    "LINT_ONLY": r"1|checks|extras",
    "SHARD": NUMBER,
    "SHARDS": NUMBER,
}


def parse(text):
    found = {}
    for word in shlex.split(text):
        name, equals, value = word.partition("=")
        if not equals or name not in ALLOWED:
            raise ValueError(f"{name!r} is not one of {' '.join(ALLOWED)} (as NAME=value)")
        if name in found:
            raise ValueError(f"{name} is given twice")
        if not re.fullmatch(ALLOWED[name], value):
            raise ValueError(f"{name}={value!r} is not a valid value")
        found[name] = value
    if ("SHARD" in found) != ("SHARDS" in found) or int(found.get("SHARD", 0)) > int(found.get("SHARDS", 0)):
        raise ValueError("SHARD and SHARDS go together, and SHARD is at most SHARDS")
    return found


def main():
    try:
        options = parse(os.environ.get("OPTIONS", ""))
    except ValueError as error:
        print(f"options: {error}", file=sys.stderr)
        return 64
    os.execvpe(sys.argv[1], sys.argv[1:], {**os.environ, **options})


if __name__ == "__main__":
    sys.exit(main())
