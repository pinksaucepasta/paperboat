#!/usr/bin/env python3
"""usage: tools/check_server_core.py   (server lint job; needs committed work and Go)

The core server builds, vets and stays free of the paid part without server/ee:
1. a copy of the commit without server/ee builds and vets, so no core package or test imports it;
2. the end-to-end test of the core (TestE2ECoreEdition, -tags coreedition) runs a server without it;
3. what is compiled into the core server names WorkOS or Stripe only where ALLOWED says why: no client, address or setting.
That the core server starts and says it has no sign-in provider: TestCoreServerStartsWithoutASignInProvider (server/internal/app).
"""

import json
import re
import subprocess
import sys
import tempfile
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
MODULE = "github.com/pinksaucepasta/paperboat/server/"

# (names, files, reason). Names that live in the database need no entry: a word of a migration, or its sqlc Go name.
ALLOWED = [
    (r"/v1/auth/workos/(state|callback)", r"httpapi/router\w*\.go", "the sign-in routes the console calls; the provider behind them is plugged in"),
    (r"workos|stripe", r"telemetry/platform\.go", "provider labels of a metric"),
    (r"workos", r"mcpauth/verifier\.go", "the provider label of the key download's metric"),
    (r"workos", r"auth/auth\.go", "the provider named in the audit log's sign-in entry"),
    (r"stripe", r"httpapi/support_handlers\.go", "the billing area a support report's request path belongs to"),
    (r"workos|stripe", r"(auth/(provider_session|signup_policy)|mcpauth/authorize|operatoractions/grant)\.go", "the value of a provider column in SQL"),
    (r"mcp_workos_revoke_\w+|workos_revoke", r"mcpauth/authorize\.go", "names of a reported fault"),
    (r"\w+", r"supportreport/(fault|signals)\.go", "the names a report may carry: faults and operations of every edition"),
]

TOKEN = re.compile(r"[\w./:-]*(?:workos|stripe)[\w./:-]*", re.I)
CODE = re.compile(r'''("(?:\\.|[^"\\\n])*"|`[^`]*`|'(?:\\.|[^'\\\n])*')|//[^\n]*|/\*.*?\*/''', re.S)
LOCK_STRIPES = {"nodeStripe"}  # accountingauthority: a striped lock, not the company


def names(source: str) -> set[str]:
    """The words of the code (comments left out) that name a provider."""
    return set(TOKEN.findall(CODE.sub(lambda m: m[1] or " ", source))) - LOCK_STRIPES


def refused(path: str, source: str, database: set[str]) -> list[str]:
    bad = []
    for name in sorted(names(source)):
        words = [w for w in re.split(r"[./:-]+", name) if TOKEN.fullmatch(w)]
        if all(w in database or re.search(r"(^|[a-z])Workos[A-Z]", w) for w in words):
            continue
        if not any(re.fullmatch(n, name) and re.search(f, path) for n, f, _ in ALLOWED):
            bad.append(name)
    return bad


def run(*args: str, cwd: Path) -> str:
    return subprocess.run(args, cwd=cwd, check=True, stdout=subprocess.PIPE, text=True).stdout


def compiled(main: str, *flags: str) -> dict[str, str]:
    """The module's own source files compiled into main."""
    out = run("go", "list", "-deps", *flags, "-json=ImportPath,Dir,GoFiles", main, cwd=REPO / "server")
    decoder, files, at = json.JSONDecoder(), {}, 0
    while at < len(out.rstrip()):
        package, at = decoder.raw_decode(out, at)
        at += 1
        if package["ImportPath"].startswith(MODULE) and not package["ImportPath"].endswith(("/dbsqlc", ".test")):
            for name in package.get("GoFiles", []):
                path = Path(package["Dir"], name)
                files[str(path.relative_to(REPO))] = path.read_text()
    return files


def main() -> int:
    migrations = (REPO / "server/internal/db/migrations").glob("*.sql")
    database = {w for f in migrations for w in re.findall(r"\w*(?:workos|stripe)\w*", f.read_text())} - {"workos", "stripe"}
    core = compiled("./cmd/paperboat-server")
    failures = [f"{path}: {name}" for path, source in sorted(core.items()) for name in refused(path, source, database)]
    failures += [f"{path} is compiled into the core server" for path in core if path.startswith("server/ee/")]
    tested = compiled("./ee/e2e", "-test", "-tags", "coreedition")
    failures += [f"{path} is in the core's end-to-end test" for path in tested if path.startswith("server/ee/") and not path.startswith("server/ee/e2e/")]
    cloud = compiled("./ee/cmd/paperboat-server")
    if len(core) < 200 or not any(refused(path, source, database) for path, source in cloud.items() if path.startswith("server/ee/")):
        failures.append("this check no longer sees the server's source")
    # An image of the core would report ready and serve nobody: the core does not know the hosted service's settings.
    if " ./ee/cmd/paperboat-server" not in (REPO / "server/deploy/Dockerfile").read_text():
        failures.append("server/deploy/Dockerfile does not build the full server")
    with tempfile.TemporaryDirectory(prefix="paperboat-core.") as copy:
        archive = subprocess.Popen(["git", "archive", "HEAD", "server", "shared"], cwd=REPO, stdout=subprocess.PIPE)
        subprocess.run(["tar", "-x", "-C", copy, "--exclude=server/ee"], stdin=archive.stdout, check=True)
        if archive.wait() != 0:
            return 1
        for command in ("build", "vet"):
            if subprocess.run(["env", "GOWORK=off", "go", command, "./..."], cwd=Path(copy, "server")).returncode != 0:
                failures.append(f"go {command} fails without server/ee")
    for failure in failures:
        print(f"core server: {failure}", file=sys.stderr)
    if not failures:
        print(f"core server: builds and vets without server/ee; {len(core)} files, no WorkOS or Stripe code")
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
