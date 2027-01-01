#!/usr/bin/env python3
"""usage: public_tree.py <commit> <new directory> <owner/repo> [--replace FILE] [--refuse FILE]

Writes the tree of <commit> as a new repository with one commit and no history: without our notes (LEAVE_OUT) and with
every reference to this repository (Go module paths, installers, images, links) pointing at <owner/repo>.
--replace FILE: lines "old new", whole words to swap (our machine names). --refuse FILE: one regular expression per line
that must not occur; every hit is printed as file:line and the exit code is 1. Both files name private things, so they
stay outside the repository."""
import argparse, concurrent.futures, glob, hashlib, itertools, os, pathlib, re, shutil, subprocess, sys

LEAVE_OUT = ("AGENTS.md", "CHECKLIST.md", "PLAN.md", "WHITEBOARD.md", "admin/AGENTS.md", "console/AGENTS.md", "console/NOTES.md",
             "tools/device-smoke/results", "tools/device-smoke/test_runner_board.py",
             "tools/progress.py", "tools/test_progress.py",  # renders CHECKLIST.md
             "tools/public_tree.py", "tools/test_public_tree.py")

# The word swap would rename a package in these ("@prettier/plugin-hermes") and break a locked install.
LOCK_FILES = ("bun.lock", "go.sum", "go.work.sum")


def rename(data: bytes, old: bytes, new: bytes) -> bytes:
    """old and new are owner/repo. A generated .pb.go holds the path with its length in the byte before it (and the
    length of the message around it two bytes earlier), so both shrink or grow with the name."""
    delta = len(new) - len(old)

    def descriptor(m):
        lengths = [m[1][0] + delta, m[2][0] + delta]
        if not all(0x23 <= n <= 0x5b for n in lengths):  # printable and no escape: still one byte in a Go string
            raise SystemExit("public_tree: a protobuf descriptor's length no longer fits; regenerate it with protoc")
        return b"B%cZ%cgithub.com/%s" % (*lengths, new)

    data = re.sub(rb"B([#-\[])Z([#-\[])github\.com/" + re.escape(old), descriptor, data)
    return re.sub(re.escape(old) + rb"(?![\w-])", new, data)


def rewrite(path, dest, old, new, words, refuse):
    """Renames one file in place; returns whether it changed and its refused lines."""
    data = pathlib.Path(path).read_bytes()
    if b"\0" in data:
        return False, []
    out = rename(data, old.encode(), new.encode()) if old.encode() in data else data
    if words and os.path.basename(path) not in LOCK_FILES:  # one pass, longest first: "x-parser x-parser" keeps a package that carries a machine's name
        by = {old.encode(): word.encode() for old, word in words}
        any_word = b"|".join(re.escape(w) for w in sorted(by, key=len, reverse=True))
        out = re.sub(rb"(?<![A-Za-z0-9])(%s)(?![A-Za-z0-9])" % any_word, lambda m: by[m[1]], out)
    if out != data:
        pathlib.Path(path).write_bytes(out)
    text, name = out.decode(errors="replace"), os.path.relpath(path, dest)
    return out != data, [f"{name}:{n}: {rx.pattern[:40]}" for rx in refuse if rx.search(text)
                         for n, line in enumerate(text.splitlines(), 1) if rx.search(line)]


def main():
    p = argparse.ArgumentParser(usage=__doc__)
    p.add_argument("commit"), p.add_argument("dest", type=pathlib.Path), p.add_argument("repo")
    p.add_argument("--replace", type=pathlib.Path), p.add_argument("--refuse", type=pathlib.Path)
    a = p.parse_args()
    if not re.fullmatch(r"[\w.-]+/[\w.-]+", a.repo):
        p.error("the repository is owner/repo")
    words = [l.split() for l in a.replace.read_text().splitlines() if l.strip()] if a.replace else []
    refuse = [re.compile(l) for l in a.refuse.read_text().splitlines() if l.strip()] if a.refuse else []
    a.dest.mkdir(parents=True)  # refuses an existing directory
    archive = subprocess.Popen(["git", "archive", a.commit], stdout=subprocess.PIPE)
    subprocess.run(["tar", "x", "-C", a.dest], stdin=archive.stdout, check=True)
    if archive.wait():
        raise SystemExit("public_tree: git archive failed")
    module = re.search(r"^module github\.com/([^/\s]+/[^/\s]+)/", (a.dest / "shared/go.mod").read_text(), re.M)[1]
    for path in LEAVE_OUT:
        target = a.dest / path
        shutil.rmtree(target) if target.is_dir() else target.unlink(missing_ok=True)

    files = [str(f) for f in sorted(a.dest.rglob("*")) if f.is_file() and not f.is_symlink()]
    with concurrent.futures.ProcessPoolExecutor(4) as pool:
        results = list(pool.map(rewrite, files, *map(itertools.repeat, (str(a.dest), module, a.repo, words, refuse)), chunksize=100))
    go = [f for f, (changed, _) in zip(files, results) if changed and f.endswith(".go")]
    hits = [hit for _, found in results for hit in found]
    if go:  # the new name sorts differently between other imports
        chunks = [go[i::4] for i in range(4) if go[i::4]]
        with concurrent.futures.ThreadPoolExecutor(4) as pool:
            for r in pool.map(lambda c: subprocess.run(["gofmt", "-w", *c]), chunks):
                r.check_returncode()

    guard = a.dest / "cli/internal/machineguard"
    if (guard / "revision.go").exists():  # it pins the hash of its package's sources, as revision_test.go computes it
        digest = hashlib.sha256()
        names = sorted(n for pattern in ("*.go", "../privatedomain/*.go") for n in glob.glob(pattern, root_dir=guard))
        for name in names:
            if not name.endswith("_test.go") and name != "revision.go":
                digest.update(name.encode() + b"\n" + (guard / name).read_bytes().replace(b"\r\n", b"\n"))
        text, n = re.subn(r'(RevisionSourceSHA256 = ")\w+', rf"\g<1>{digest.hexdigest()}", (guard / "revision.go").read_text())
        if n != 1:
            raise SystemExit("public_tree: machineguard/revision.go has no RevisionSourceSHA256")
        (guard / "revision.go").write_text(text)

    owner = a.repo.split("/")[0]
    git = ["git", "-C", a.dest, "-c", f"user.name={owner}", "-c", f"user.email={owner}@users.noreply.github.com"]
    env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}  # never this machine's own identity
    subprocess.run([*git, "init", "-q", "-b", "main"], check=True, env=env)
    subprocess.run([*git, "add", "-Af", "."], check=True, env=env)
    subprocess.run([*git, "commit", "-q", "--no-verify", "-m", "Paperboat"], check=True, env=env)
    print("\n".join(hits))
    print(f"{a.dest}: {len(go)} Go files renamed, {len(hits)} refused lines", file=sys.stderr)
    return bool(hits)


if __name__ == "__main__":
    sys.exit(main())
