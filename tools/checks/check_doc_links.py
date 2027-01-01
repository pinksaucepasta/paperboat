#!/usr/bin/env python3
"""Fails when a relative link in a tracked Markdown file points at a missing file, or when a package has no README with the
headings CONTRIBUTING.md names.

Usage: tools/checks/check_doc_links.py          (run by tools/ci/job.sh policy)

Links to other sites, to anchors within the same page, and mailto: are ignored.
A link to a file may carry an #anchor; only the file must exist. In marketing/ a root link (/pricing/) is a site
route: it must match a page under marketing/src/pages or a file under marketing/public.
"""
import re
import subprocess
import sys
from pathlib import Path
from urllib.parse import unquote

REPO = Path(__file__).resolve().parents[2]
LINK = re.compile(r"(?<!\!)\[[^\]\n]*\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)|(?<=\!)\[[^\]\n]*\]\(([^)\s]+)\)")
FENCE = re.compile(r"^\s*(```|~~~)")
SITE = "marketing/"
PACKAGES = ("cli", "server", "relay", "edge", "helper", "shared", "console", "admin", "packages/ui", "app", "marketing", "brand",
            "status", "deploy", "e2e")
HEADINGS = ["How it works", "Run it", "Test it", "Settings", "Layout", "Licence"]


def targets(text: str):
    """Yield (line number, link target) outside fenced code blocks."""
    fenced = False
    for number, line in enumerate(text.splitlines(), 1):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if fenced:
            continue
        line = re.sub(r"`[^`\n]*`", "", line)
        for match in LINK.finditer(line):
            yield number, match.group(1) or match.group(2)


def broken(files: dict[str, str], exists) -> list[str]:
    found = []
    for path in sorted(files):
        for number, target in targets(files[path]):
            if re.match(r"^([a-z][a-z0-9+.-]*:|#|//)", target, re.I):
                continue
            relative = unquote(target.split("#", 1)[0])
            if not relative:
                continue
            if relative.startswith("/") and path.startswith(SITE):
                # A site page links to a route of the marketing site, not to a repository file.
                route = relative.strip("/") or "index"
                candidates = [f"{SITE}public/{route}"] + [f"{SITE}src/pages/{route}{end}" for end in
                                                           (".astro", ".md", ".ts", "/index.astro")]
                if not any(exists(Path(c)) for c in candidates):
                    found.append(f"{path}:{number}: {target}")
                continue
            if path == ".github/pull_request_template.md" and relative.startswith("../blob/main/"):
                # Shown as a pull request's text, where the link starts at /<owner>/<repository>/pull/<number>.
                relative = "/" + relative.removeprefix("../blob/main/")
            resolved = (Path(path).parent / relative) if not relative.startswith("/") else Path(relative.lstrip("/"))
            if not exists(Path(resolved.as_posix())):
                found.append(f"{path}:{number}: {target}")
    return found


def without_headings(files: dict[str, str]) -> list[str]:
    """Packages whose README is missing, starts without saying what the package is, or has other headings."""
    found = []
    for package in PACKAGES:
        path = f"{package}/README.md"
        prose = re.sub(r"^```.*?^```", "", files.get(path, ""), flags=re.S | re.M)
        if path not in files:
            found.append(f"{path}: missing")
        elif re.findall(r"^## (.+?)\s*$", prose, re.M) != HEADINGS or not re.match(r"# .+\n+[^#\s]", prose):
            found.append(f"{path}: wants a title, what it is, then the headings {', '.join(HEADINGS)}")
    return found


def main() -> int:
    names = subprocess.run(["git", "-C", str(REPO), "ls-files", "-z", "--cached", "--others", "--exclude-standard", "*.md"],
                           capture_output=True, check=True).stdout.decode().split("\0")
    files = {n: (REPO / n).read_text("utf-8", "replace") for n in names if n and (REPO / n).is_file()
             and "node_modules/" not in n and "/testdata/" not in n}
    problems = broken(files, lambda p: (REPO / p).exists() or (REPO / p).is_symlink())
    if problems:
        print("Broken relative links in documentation:")
        print("\n".join("  " + p for p in problems))
    unlike = without_headings(files)
    if unlike:
        print("Package READMEs (CONTRIBUTING.md, Where things go):")
        print("\n".join("  " + p for p in unlike))
    if problems or unlike:
        return 1
    print(f"OK: relative links resolve in {len(files)} Markdown files")
    return 0


if __name__ == "__main__":
    sys.exit(main())
