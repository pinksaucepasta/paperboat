#!/usr/bin/env python3
"""What one shard of a CI job runs, for tools/ci/job.sh (SHARD and SHARDS of .circleci/continue.yml).

  tools/ci/shards.py --job cli|server --shards 5 --shard 1   the shard's packages, space separated
  tools/ci/shards.py --job e2e --shards 5 --shard 1          the shard's go test -run pattern: its update-matrix cells

Go packages are balanced by the seconds in tools/ci/shard-weights.json; a package missing there weighs DEFAULT seconds.
"""
import argparse, json, subprocess, sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
WEIGHTS = ROOT / "tools/ci/shard-weights.json"
DEFAULT = 2  # seconds of a package not in the weights file

# The cells of server/ee/e2e/e2e_update_matrix_test.go updateMatrix() (update-matrix/<id>_<name>_<path>; paths default to
# P1,P2, S1 runs P3 only) and the seconds each takes in CircleCI. A shard takes about 560 s of setup before its cells;
# S11_offline_P3 is the longest cell and fills a shard alone. tools/ci/test_shards.py fails when this table and the Go
# test's states differ.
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


def split(weight, count):
    """Longest first: each unit goes to the lightest shard. Returns [(seconds, [units])]."""
    shards = [[0, []] for _ in range(count)]
    for unit in sorted(weight, key=lambda u: (-weight[u], u)):
        lightest = min(shards, key=lambda s: s[0])
        lightest[0] += weight[unit]
        lightest[1].append(unit)
    return [(seconds, sorted(units)) for seconds, units in shards if units]


def packages(job):
    """Relative paths (./internal/x) of the job's packages that have tests, from git (no Go toolchain needed)."""
    out = subprocess.run(["git", "ls-files", "--", f"{job}/**/*_test.go"], cwd=ROOT,
                         capture_output=True, text=True, check=True).stdout
    found = set()
    for line in out.splitlines():
        package = (ROOT / line).parent.relative_to(ROOT / job).as_posix()
        found.add("./" + package if package != "." else "./...")
    return sorted(found)


def e2e_shards(count):
    """(seconds, cells, -run pattern) per shard, cells balanced by their measured seconds."""
    return [(seconds, cells, "TestE2ECore/update-matrix/^(" + "|".join(cells) + ")$")
            for seconds, cells in split(dict(E2E_CELLS), count)]


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--job", required=True)
    parser.add_argument("--shards", type=int, required=True)
    parser.add_argument("--shard", type=int, required=True, help="1-based")
    args = parser.parse_args()
    if args.job == "e2e":
        print(e2e_shards(args.shards)[args.shard - 1][2])
        return 0
    weights = json.loads(WEIGHTS.read_text())
    print(" ".join(split({pkg: weights.get(pkg, DEFAULT) for pkg in packages(args.job)}, args.shards)[args.shard - 1][1]), end="")  # no line end: Windows would add a \r to the last package
    return 0


if __name__ == "__main__":
    sys.exit(main())
