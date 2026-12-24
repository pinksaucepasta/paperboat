#!/usr/bin/env python3
"""Split one job into shards and run one CircleCI narrow pipeline per shard at once.

  tools/ci-shard-circle.py [--job cli] [--shards 5] [--weights tools/ci-shard-weights-linux.json] [--dry] [--timeout 5400]
  tools/ci-shard-circle.py --job e2e [--dry]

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

# The cells of server/ee/e2e/e2e_update_matrix_test.go updateMatrix() (update-matrix/<id>_<name>_<path>; paths default to P1,P2, S1
# runs P3 only) and the seconds each took in CircleCI (the mean of the e2e shards of three main runs, 2026-12-15 and 2026-12-17). A shard
# takes about 560 s of setup before its cells; S11_offline_P3 is the longest cell and fills a shard alone, so no shard but that one is the
# long pole. tools/test_ci_shards.py fails when this table and the Go test's states differ.
E2E_CELLS = {
    "S1_healthy_P3": 225, "S2_stopped_P1": 14, "S2_stopped_P2": 16, "S2_stopped_P3": 159, "S3_signed_out_P1": 25, "S3_signed_out_P2": 82,
    "S3_signed_out_P3": 177, "S4_revoked_P1": 24, "S4_revoked_P2": 84, "S4_revoked_P3": 166, "S5_revoked_stopped_P1": 25,
    "S5_revoked_stopped_P2": 21, "S5_revoked_stopped_P3": 177, "S6_never_paired_P1": 16, "S6_never_paired_P2": 80, "S6j_joins_at_server_version_P3": 100, "S7_host_killed_P1": 21,
    "S7_host_killed_P2": 79, "S7_host_killed_P3": 222, "S8_interrupted_P1": 21, "S8_interrupted_P2": 79, "S8_interrupted_P3": 81,
    "S9_two_at_once_P1": 20, "S9_two_at_once_P2": 80, "S10_service_disabled_P1": 20, "S10_service_disabled_P2": 77,
    "S10_service_disabled_P3": 155, "S11_offline_P1": 21, "S11_offline_P2": 78, "S11_offline_P3": 824, "S11n_network_down_P1": 23,
    "S11n_network_down_P2": 77, "S12_downgrade_then_upgrade_P1": 23, "S12_downgrade_then_upgrade_P2": 211,
}
E2E_SHARDS = 5  # S11_offline_P3 alone (~824 s of cells) and four shards of ~640 s each: the same wall time as six shards with one runner less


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
    """(seconds, cells, -run pattern) per shard, cells balanced by their measured seconds."""
    return [(seconds, cells, "TestE2ECore/update-matrix/^(" + "|".join(cells) + ")$")
            for seconds, cells in shards_mod.split_even(dict(E2E_CELLS), count)]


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
    shards = args.shards or (E2E_SHARDS if args.job == "e2e" else 5)
    units = []  # (label, command, description)
    if args.job == "e2e":
        plan = e2e_shards(shards)
        if args.shard is not None:
            if args.print:
                print(plan[args.shard - 1][2])
                return 0
            plan = [plan[args.shard - 1]]
        for number, (seconds, cells, pattern) in enumerate(plan, 1):
            print(f"shard {number}: {len(cells)} cells, ~{seconds}s, -run '{pattern}'", flush=True)
            units.append((f"shard {number}", [str(ROOT / "tools/circle-test.sh"), "e2e", "-run", pattern],
                          f"{len(cells)} cells, ~{seconds}s"))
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
