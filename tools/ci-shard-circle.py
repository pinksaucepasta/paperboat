#!/usr/bin/env python3
"""Split one job into shards and run one CircleCI narrow pipeline per shard at once.

  tools/ci-shard-circle.py [--job cli] [--shards 5] [--weights tools/ci-shard-weights-linux.json] [--dry] [--timeout 5400]
  tools/ci-shard-circle.py --job e2e --shards 6 [--dry]

A Go job (cli, server) shards by package: each shard is `tools/circle-test.sh <job> -p "<packages>"`.
The e2e job shards by update-matrix state set: each shard is `tools/circle-test.sh e2e -run
'TestE2ECore/update-matrix/(S2_|S5_)'` (the parent still runs its setup, core asserts and restarts; only the matrix
cells split). Every shard is its own pipeline on its own ci/ branch, so all shards run at the same time (CircleCI
runs up to 30 jobs together). The unsharded job still covers go vet, the source-policy checks and the module extras
(tools/ci-job.sh PACKAGES / RUN); an e2e -run that matches no cell fails its shard. Prints one line per shard and
the wall clock; exit 1 if any shard failed. The weights file maps a module package path (./internal/x) to its Linux
seconds (tools/ci-shard-weights-linux.json); a package missing from it weighs DEFAULT seconds.
"""
import argparse, importlib.util, json, subprocess, sys, threading, time
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
DEFAULT = 2  # seconds of a package not in the weights file

# States of server/internal/app/e2e_update_matrix_test.go updateMatrix() and their cell counts
# (paths default to P1,P2; S1 runs P3 only). A cell is update-matrix/<id>_<name>_<path>; the trailing _ in a
# shard pattern keeps S1_ from matching S11_/S12_ and S11_ from matching S11n_.
E2E_STATES = {"S1": 1, "S2": 3, "S3": 3, "S4": 3, "S5": 3, "S6": 2, "S7": 3, "S8": 3,
              "S9": 2, "S10": 3, "S11": 3, "S11n": 2, "S12": 2}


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


def e2e_shards(count):
    """(cells, -run pattern) per shard, states balanced by cell count."""
    plan = shards_mod.split_even(dict(E2E_STATES), count)
    out = []
    for cells, states in plan:
        ordered = sorted(states, key=lambda s: (int(s[1:].rstrip("n")), s))
        pattern = "TestE2ECore/update-matrix/(" + "|".join(s + "_" for s in ordered) + ")"
        out.append((cells, ordered, pattern))
    return out


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--job", default="cli")
    parser.add_argument("--shards", type=int, default=None)
    parser.add_argument("--shard", type=int, default=None,
                        help="with --print, emit only this shard (1-based): its packages, or the e2e -run pattern")
    parser.add_argument("--print", action="store_true",
                        help="print only, for tools/ci-job.sh: the shard's packages (space separated) or -run pattern")
    parser.add_argument("--weights", default=str(ROOT / "tools/ci-shard-weights-linux.json"))
    parser.add_argument("--dry", action="store_true", help="print the shards, dispatch nothing")
    parser.add_argument("--timeout", type=int, default=5400)
    args = parser.parse_args()
    shards = args.shards or (6 if args.job == "e2e" else 5)
    units = []  # (label, command, description)
    if args.job == "e2e":
        plan = e2e_shards(shards)
        if args.shard is not None:
            if args.print:
                print(plan[args.shard - 1][2])
                return 0
            plan = [plan[args.shard - 1]]
        for number, (cells, states, pattern) in enumerate(plan, 1):
            print(f"shard {number}: {cells} cells ({', '.join(states)}), -run '{pattern}'", flush=True)
            units.append((f"shard {number}", [str(ROOT / "tools/circle-test.sh"), "e2e", "-run", pattern],
                          f"{cells} cells ({', '.join(states)})"))
    else:
        if args.job in ("server", "edge") and not Path(args.weights).exists():
            print(f"no weights file {args.weights}: shard by package count only", flush=True)
            weights = {}
        else:
            weights = json.loads(Path(args.weights).read_text()) if Path(args.weights).exists() else {}
        found = packages(args.job)
        weighed = {pkg: weights.get(pkg, DEFAULT) for pkg in found}
        plan = shards_mod.split_even(weighed, shards)
        if args.shard is not None:
            if args.print:
                print(" ".join(plan[args.shard - 1][1]))
                return 0
            plan = [plan[args.shard - 1]]
        for number, (seconds, pkgs) in enumerate(plan, 1):
            print(f"shard {number}: {len(pkgs)} packages, ~{seconds}s", flush=True)
            units.append((f"shard {number}", [str(ROOT / "tools/circle-test.sh"), args.job,
                          "--shard", str(number), "--shards", str(shards)],
                          f"{len(pkgs)} packages, ~{seconds}s"))
    if args.dry:
        for label, cmd, desc in units:
            print(f"{label}: {' '.join(cmd)}")
        return 0
    results, threads, start = {}, [], time.time()

    def worker(label, cmd, desc, results):
        for attempt in (1, 2, 3):
            startAttempt = time.time()
            done = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True)
            text = done.stdout + done.stderr
            if done.returncode == 0 or time.time() - startAttempt > 120:
                break  # passed, or it really ran: no retry
            print(f"{label}: attempt {attempt} died in {int(time.time() - startAttempt)}s, retrying", flush=True)
            time.sleep(30)
        failing = [l for l in text.splitlines() if "FAIL" in l][:6]
        if done.returncode != 0 and not failing:
            failing = text.splitlines()[-5:]  # a start failure has no FAIL lines; keep its error
        results[label] = done.returncode
        print(f"{label} ({desc}): {'ok' if done.returncode == 0 else 'FAIL'} in {int(time.time() - start)}s" +
              (f" failing: {failing}" if failing else ""), flush=True)

    for label, cmd, desc in units:
        thread = threading.Thread(target=worker, args=(label, cmd, desc, results))
        thread.start()
        threads.append(thread)
    for thread in threads:
        thread.join(timeout=max(1, args.timeout - (time.time() - start)))
    alive = [t.is_alive() for t in threads]
    bad = any(results.get(label, 1) != 0 for label, _, _ in units) or any(alive)
    print(f"circle shards: {'FAIL' if bad else 'PASS'} in {int(time.time() - start)}s")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(main())
