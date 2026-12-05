#!/usr/bin/env python3
"""Static check of a release's new migrations before its canary migrates (deploy/README.md "Release deploy", step b).

The canary and the previous server share one database, so a migration applied in the canary phase must keep the
previous server working. Refused unless the file is marked post-deploy (first line `-- +paperboat post-deploy`, run only
after the promote): DROP TABLE / DROP COLUMN, row DML (INSERT/UPDATE/DELETE/MERGE), a column type change, and an added
constraint without NOT VALID. Pre-deploy migrations also may not come after a post-deploy one: the canary stops at the
first pending post-deploy migration (server/internal/db/migrations.go MigratePreDeploy).
Prior art: GitLab post-deployment migrations (https://docs.gitlab.com/development/database/post_deployment_migrations/),
strong_migrations' unsafe operations (https://github.com/ankane/strong_migrations), squawk's rules (ban-drop-column,
ban-drop-table, changing-column-type, adding-foreign-key-constraint, constraint-missing-not-valid; https://squawkhq.com).
This is a statement-level guard, not a SQL parser; quoted text and $$ bodies (function definitions) are opaque.

Usage: migration_check.py <serving commit> <release commit>   (run in a checkout that has both); exit 1 on a refusal.
"""
import re, subprocess, sys
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent  # git runs in this checkout, whatever the caller's directory
DIRECTORY = "server/internal/db/migrations"
MARKER = "-- +paperboat post-deploy"
TOKENS = re.compile(r"(?s)--[^\n]*|/\*.*?\*/|'(?:''|[^'])*'|\"(?:\"\"|[^\"])*\"|\$\w*\$|;|[^\s;'\"$/-]+|.")
RULES = [
    (re.compile(r"^DROP\s+TABLE\b"), "drops a table"),
    (re.compile(r"^ALTER\s+TABLE\b.*\bDROP\s+(?:COLUMN\s+)?(?!CONSTRAINT\b|DEFAULT\b|NOT\b|IDENTITY\b|EXPRESSION\b)"),
     "drops a column"),
    (re.compile(r"^(?:INSERT|UPDATE|DELETE|MERGE)\b|^WITH\b.*\b(?:INSERT|UPDATE|DELETE|MERGE)\b"), "changes rows (DML)"),
    (re.compile(r"^ALTER\s+TABLE\b.*\bALTER\s+(?:COLUMN\s+)?\S+\s+(?:SET\s+DATA\s+)?TYPE\b"), "changes a column type"),
    (re.compile(r"^ALTER\s+(?:TABLE|VIEW)\b.*\bRENAME\b"), "renames a table or column"),
    (re.compile(r"^TRUNCATE\b"), "truncates a table"),
    (re.compile(r"^ALTER\s+TABLE\b.*\bSET\s+NOT\s+NULL\b"), "sets NOT NULL on a column"),
    (re.compile(r"^ALTER\s+TABLE\b.*\bADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?(?!CONSTRAINT\b|FOREIGN\b|CHECK\b|UNIQUE\b|PRIMARY\b|EXCLUDE\b)"
                r"(?:(?!\bDEFAULT\b)[^,])*\bNOT\s+NULL\b(?:(?!\bDEFAULT\b)[^,])*(?:,|$)"), "adds a NOT NULL column without a default"),
]
CONSTRAINT = re.compile(r"\bADD\s+(?:CONSTRAINT\s+\S+\s+)?(?:FOREIGN\s+KEY|CHECK|UNIQUE|PRIMARY\s+KEY|EXCLUDE)\b")


def statements(body):
    """Upper-cased statements with comments, literals and $$ bodies blanked."""
    out, current, dollar = [], [], ""
    for token in TOKENS.findall(body):
        if dollar:
            dollar = "" if token == dollar else dollar
            continue
        if token.startswith(("--", "/*")):
            current.append(" ")
        elif token.startswith("$") and token.endswith("$") and len(token) >= 2:
            dollar = token
            current.append(" body ")
        elif token.startswith(("'", '"')):
            current.append(" quoted ")
        elif token == ";":
            out.append(" ".join("".join(current).split()).upper())
            current = []
        else:
            current.append(token)
    out.append(" ".join("".join(current).split()).upper())
    return [s for s in out if s and not s.startswith("+GOOSE")]


def problems(body):
    """Only the Up section runs at deploy time (strong_migrations and squawk judge the same); no Down marker: all of it."""
    body = re.split(r"(?m)^--\s*\+goose\s+Down\b", body, maxsplit=1)[0]
    found = []
    for statement in statements(body):
        found += [why for rule, why in RULES if rule.search(statement)]
        for clause in re.split(r"\bADD\s+", statement)[1:]:
            if CONSTRAINT.match("ADD " + clause) and "NOT VALID" not in clause:
                found.append("adds a constraint without NOT VALID")
    return sorted(set(found))


def check(files):
    """files: [(name, body)] of the new migrations; returns the refusals as text lines."""
    refused, post_seen = [], ""
    for name, body in sorted(files, key=lambda f: int(f[0].split("_", 1)[0])):
        if body.startswith(MARKER):
            post_seen = post_seen or name
            continue
        if post_seen:
            refused.append(f"{name}: a pre-deploy migration after post-deploy {post_seen}; renumber it before")
        refused += [f"{name}: {why}; mark it post-deploy (first line '{MARKER}')" for why in problems(body)]
    return refused


def git(*args):
    return subprocess.run(["git", *args], cwd=REPO, capture_output=True, text=True, check=True, timeout=120).stdout


def main(argv):
    if len(argv) != 3:
        sys.exit(__doc__)
    old, new = argv[1], argv[2]
    names = git("diff", "--name-only", "--diff-filter=AM", old, new, "--", DIRECTORY).split()
    files = [(n.rsplit("/", 1)[1], git("show", f"{new}:{n}")) for n in names if n.endswith(".sql")]
    refused = check(files)
    for line in refused:
        print("refused:", line)
    print(f"migration check: {len(files)} new migration(s), {len(refused)} refusal(s)")
    return 1 if refused else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
