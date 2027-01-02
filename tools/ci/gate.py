#!/usr/bin/env python3
"""The CI check of a commit: waits until CircleCI's jobs for the commit have all reported, and fails unless every one of them, and CircleCI's own
`gate` job, passed. Run by the `CI` job of .github/workflows/test.yml after the macOS and Windows jobs, so one check means "every Linux job and every
macOS and Windows job of this commit is green".

  tools/ci/gate.py --repo OWNER/NAME --sha SHA [--timeout SECONDS] [--start-wait SECONDS] [--inherit SHA] [--since TIME] [--no-circleci]

CircleCI reports each job to GitHub as a commit status or a check run named `ci/circleci: <job>` (read with `gh api`, the GH_TOKEN of the
job). Every job is waited for, so one run reports every failure; the exit status is 1 on a failure, on a gate that never ran and on a timeout.
No job reported within --start-wait (default 600) means CircleCI did not start for this commit, which is a failure too.
--inherit names the earlier commit whose code this one has unchanged (tools/ci/changes.py): its test.yml push run must also have passed.
--since (2027-01-02T01:15:00Z) ignores what CircleCI reported earlier: the nightly run repeats the jobs of a commit that are green already.
--no-circleci: GitHub's machines ran the Linux jobs (tools/README.md), so only --inherit is waited for."""
import argparse, json, subprocess, sys, time

PREFIX = "ci/circleci"


def gh(path):
    out = subprocess.run(["gh", "api", "--paginate", path], capture_output=True, text=True, timeout=60)
    if out.returncode != 0:
        raise OSError(out.stderr.strip()[-200:] or f"gh api exited {out.returncode}")
    return out.stdout


def pages(text):
    """The JSON documents of `gh api --paginate` output: one per page, back to back (a string may hold any text, so no splitting on it)."""
    decoder, at, docs = json.JSONDecoder(), 0, []
    while True:
        while at < len(text) and text[at].isspace():
            at += 1
        if at >= len(text):
            return docs
        doc, at = decoder.raw_decode(text, at)
        docs.append(doc)


def circle_jobs(repo, sha, fetch=gh, since=""):
    """{job name: 'pending' | 'success' | 'failure'} of the CircleCI jobs reported for the commit since then, from statuses and check runs."""
    jobs = {}
    for page in pages(fetch(f"repos/{repo}/commits/{sha}/status?per_page=100")):
        for s in page.get("statuses", []):
            if s.get("context", "").startswith(PREFIX) and s.get("updated_at", "") >= since:
                jobs[s["context"]] = {"success": "success", "pending": "pending"}.get(s.get("state"), "failure")
    for page in pages(fetch(f"repos/{repo}/commits/{sha}/check-runs?per_page=100")):
        for run in page.get("check_runs", []):
            if (run.get("started_at") or "") < since:
                continue
            if run.get("name", "").startswith(PREFIX) or (run.get("app") or {}).get("slug") == "circleci":
                done = run.get("status") == "completed"
                jobs[run["name"]] = ("success" if run.get("conclusion") in ("success", "neutral", "skipped") else "failure") if done else "pending"
    return jobs


def verdict(jobs, waited, start_wait):
    """(done, ok, message). Not done: keep waiting."""
    if not jobs:
        return (waited >= start_wait), False, "no CircleCI job reported for this commit (is the pipeline running for it?)"
    if any(v == "pending" for v in jobs.values()):
        return False, False, f"waiting for {sorted(n for n, v in jobs.items() if v == 'pending')}"
    failed = sorted(n for n, v in jobs.items() if v == "failure")
    if failed:
        return True, False, f"CircleCI jobs failed: {failed}"
    if not any(n.endswith("gate") for n in jobs):
        return False, False, "every reported job passed, the gate job has not reported yet"
    return True, True, f"all {len(jobs)} CircleCI jobs passed"


def run_verdict(repo, sha, fetch=gh):
    """(done, ok, message) of the test.yml push runs of the inherited commit."""
    runs = [r for page in pages(fetch(f"repos/{repo}/actions/workflows/test.yml/runs?head_sha={sha}&event=push&per_page=100"))
            for r in page.get("workflow_runs", [])]
    if any(r.get("conclusion") == "success" for r in runs):
        return True, True, f"the run of {sha} passed"
    if any(r.get("status") != "completed" for r in runs):
        return False, False, f"waiting for the run of {sha}"
    return True, False, f"the run of {sha} {'did not pass' if runs else 'is missing'}"


def main_ci_state(repo, sha, fetch=gh):
    """The conclusion of the newest `CI` check run of the commit's run on main ('pending' while it runs), or 'missing'. A run of the same SHA
    on another branch (a ci/** or batch/** copy, cancelled or red) is not the verdict of main and is never read: fail closed on main's own."""
    suites = {s["id"] for page in pages(fetch(f"repos/{repo}/commits/{sha}/check-suites?per_page=100"))
              for s in page.get("check_suites", []) if s.get("head_branch") == "main"}
    runs = [r for page in pages(fetch(f"repos/{repo}/commits/{sha}/check-runs?check_name=CI&per_page=100"))
            for r in page.get("check_runs", []) if r.get("name") == "CI" and (r.get("check_suite") or {}).get("id") in suites]
    return (max(runs, key=lambda r: r["id"]).get("conclusion") or "pending") if runs else "missing"


def main(argv=None, fetch=gh, now=time.monotonic, sleep=time.sleep):
    parser = argparse.ArgumentParser()
    parser.add_argument("--repo", required=True)
    parser.add_argument("--sha", required=True)
    parser.add_argument("--main-ci-state", action="store_true")  # print main_ci_state and exit (release.yml polls it)
    parser.add_argument("--timeout", type=int, default=8400)
    parser.add_argument("--start-wait", type=int, default=600)
    parser.add_argument("--interval", type=int, default=60)
    parser.add_argument("--inherit")
    parser.add_argument("--since", default="")
    parser.add_argument("--no-circleci", action="store_true")
    args = parser.parse_args(argv)
    if args.main_ci_state:
        print(main_ci_state(args.repo, args.sha, fetch))
        return 0
    begin, message = now(), ""
    while True:
        waited = now() - begin
        try:
            if args.no_circleci:
                done, ok, message = True, True, "the Linux jobs ran on GitHub"
            else:
                done, ok, message = verdict(circle_jobs(args.repo, args.sha, fetch, args.since), waited, args.start_wait)
            if args.inherit:  # both are waited for, so one run reports every failure
                run_done, run_ok, run_message = run_verdict(args.repo, args.inherit, fetch)
                done, ok, message = done and run_done, ok and run_ok, f"{message}; {run_message}"
        except (OSError, ValueError, subprocess.SubprocessError) as error:  # a failed poll (rate limit, network) is retried until the timeout
            done, ok, message = False, False, f"could not read the commit's statuses: {error}"
        print(f"ci gate ({int(waited)} s): {message}", flush=True)
        if done:
            return 0 if ok else 1
        if waited >= args.timeout:
            print(f"ci gate: gave up after {args.timeout} s: {message}", file=sys.stderr)
            return 1
        sleep(args.interval)


if __name__ == "__main__":
    sys.exit(main())
