#!/usr/bin/env python3
"""Fails when a relative link in a tracked Markdown file points at a missing file, or when a package has no README with the
headings CONTRIBUTING.md names, when a static copy of the brand mark differs from brand/, or
when docs/site/docs.json and the pages of the documentation site differ.

Usage: tools/checks/check_doc_links.py          (run by tools/ci/job.sh policy)

Links to other sites, to anchors within the same page, and mailto: are ignored.
A link to a file may carry an #anchor; only the file must exist. In marketing/ a root link (/pricing/) is a site
route: it must match a page under marketing/src/pages or a file under marketing/public.
"""
import json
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
            "status", "tools/release", "e2e")
HEADINGS = ["What it is", "How it works", "Run it", "Test it", "Settings", "Layout", "Licence"]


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
                candidates = [f"{SITE}public/{route}", f"{SITE}src/{route}.md"] + [f"{SITE}src/pages/{route}{end}" for end in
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
    """Packages whose README is missing or has other headings."""
    found = []
    for package in PACKAGES:
        path = f"{package}/README.md"
        prose = re.sub(r"^```.*?^```", "", files.get(path, ""), flags=re.S | re.M)
        if path not in files:
            found.append(f"{path}: missing")
        elif re.findall(r"^## (.+?)\s*$", prose, re.M) != HEADINGS:
            found.append(f"{path}: wants the headings {', '.join(HEADINGS)}")
    return found


def brand_copies(root: Path) -> list[str]:
    """The files that cannot import from brand/ and so carry a copy of the mark."""
    found = []
    if (root / "docs/site/favicon.svg").read_bytes() != (root / "brand/public/favicon.svg").read_bytes():
        found.append("docs/site/favicon.svg: differs from brand/public/favicon.svg; copy that file")
    mark = re.search(r'boatPath =\s*"([^"]+)"', (root / "brand/src/brand.ts").read_text())[1]
    for copy in ("console/app/icon.svg", "admin/app/icon.svg"):
        if mark not in (root / copy).read_text():
            found.append(f"{copy}: its boat is not boatPath of brand/src/brand.ts")
    return found


def site_pages(root: Path) -> list[str]:
    """Pages of docs/site that its menu (docs.json) lacks, entries of the menu without a page, and links to no page."""
    site = root / "docs/site"
    pages = {p.relative_to(site).with_suffix("").as_posix() for p in site.rglob("*.mdx")}

    def listed(group) -> list[str]:
        return [name for page in group["pages"] for name in ([page] if isinstance(page, str) else listed(page))]

    menu = {name for group in json.loads((site / "docs.json").read_text())["navigation"]["groups"] for name in listed(group)}
    found = [f"docs/site/{name}.mdx: not in docs.json" for name in sorted(pages - menu)]
    found += [f"docs/site/docs.json: {name} has no page" for name in sorted(menu - pages)]
    for name in sorted(pages):
        for number, target in targets((site / f"{name}.mdx").read_text()):
            route = target.split("#", 1)[0].strip("/")
            if target.startswith("/") and route and route not in pages:
                found.append(f"docs/site/{name}.mdx:{number}: {target}")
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
    site = site_pages(REPO)
    if site:
        print("Documentation site:")
        print("\n".join("  " + p for p in site))
    copies = brand_copies(REPO)
    if copies:
        print("Copies of the brand mark:")
        print("\n".join("  " + p for p in copies))
    if problems or unlike or site or copies:
        return 1
    print(f"OK: relative links resolve in {len(files)} Markdown files")
    return 0


if __name__ == "__main__":
    sys.exit(main())
