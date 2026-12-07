#!/usr/bin/env python3
"""Split one Go module's packages into shards balanced by recorded test seconds and run one CircleCI narrow pipeline per shard at once.

  tools/ci-shard-circle.py [--job cli] [--shards 5] [--weights tools/ci-shard-weights-linux.json] [--dry] [--timeout 5400]

Each shard is `tools/circle-test.sh <job> -p "<packages>"`: its own pipeline on its own ci/ branch, so every shard
runs at the same time (CircleCI runs up to 30 jobs together). A shard runs only its packages' go test; the unsharded
job still covers go vet, the source-policy checks and the module extras (tools/ci-job.sh PACKAGES). Prints one line
per shard and the wall clock; exit 1 if any shard failed. The weights file maps a module package path (./internal/x)
to its Linux seconds (tools/ci-shard-weights-linux.json); a package missing from it weighs DEFAULT seconds.
"""
import argparse, importlib.util, json, subprocess, sys, threading, time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT = 2  # seconds of a package not in the weights file


spec = importlib.util.spec_from_file_location("ci_shards", ROOT / "tools/ci-shards.py")
shards_mod = importlib.util.module_from_spec(spec)
spec.loader.exec_module(shards_mod)


def packages(job):
    """Relative paths (./internal/x) of the job's packages that have tests, from git (no Go toolchain needed)."""
    out = subprocess.run(["git", "ls-files", "--", f"{job}/**/*_test.go"], cwd=ROOT,
                         capture_output=True, text=True, check=True).stdout
    found = set()
    for line in out.splitlines():
        package = str((ROOT / Path(line)).parent.relative_to(ROOT / job))
        found.add("./" + package if package != "." else "./...")
    return sorted(found)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--job", default="cli")
    parser.add_argument("--shards", type=int, default=5)
    parser.add_argument("--weights", default=str(ROOT / "tools/ci-shard-weights-linux.json"))
    parser.add_argument("--dry", action="store_true", help="print the shards, dispatch nothing")
    parser.add_argument("--timeout", type=int, default=5400)
    args = parser.parse_args()
    if args.job in ("server", "edge") and not Path(args.weights).exists():
        print(f"no weights file {args.weights}: shard by package count only", flush=True)
        weights = {}
    else:
        weights = json.loads(Path(args.weights).read_text()) if Path(args.weights).exists() else {}
    found = packages(args.job)
    weighed = {pkg: weights.get(pkg, DEFAULT) for pkg in found}
    plan = shards_mod.split_even(weighed, args.shards)
    for number, (seconds, pkgs) in enumerate(plan, 1):
        print(f"shard {number}: {len(pkgs)} packages, ~{seconds}s", flush=True)
    if args.dry:
        for number, (_, pkgs) in enumerate(plan, 1):
            print(f"shard {number}: {' '.join(pkgs)}")
        return 0
    results, threads, start = {}, [], time.time()

    def worker(number, pkgs, results):
        cmd = [str(ROOT / "tools/circle-test.sh"), args.job, "-p", " ".join(pkgs)]
        done = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True)
        text = done.stdout + done.stderr
        failing = [l for l in text.splitlines() if "FAIL" in l][:6]
        results[number] = done.returncode
        print(f"shard {number}: {'ok' if done.returncode == 0 else 'FAIL'} in {int(time.time() - start)}s" +
              (f" failing: {failing}" if failing else ""), flush=True)

    for number, (_, pkgs) in enumerate(plan, 1):
        thread = threading.Thread(target=worker, args=(number, pkgs, results))
        thread.start()
        threads.append(thread)
    for thread in threads:
        thread.join(timeout=max(1, args.timeout - (time.time() - start)))
    alive = [t.is_alive() for t in threads]
    bad = any(results.get(n, 1) != 0 for n in range(1, len(plan) + 1)) or any(alive)
    print(f"circle shards: {'FAIL' if bad else 'PASS'} in {int(time.time() - start)}s")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
