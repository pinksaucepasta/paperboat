#!/usr/bin/env python3
"""Opens or updates one GitHub issue per flaky test of a commit: "flaky test: <import path>.<TestName>".

A flaky test is one tools/testwrapper.py saw fail and then pass on retry; it appends a line to flaky/flaky.jsonl of its job. The
CircleCI jobs keep that file as an artifact (public, read without a token), the macOS and Windows jobs upload it as `flaky-*`.

  tools/flaky_issues.py --repo OWNER/NAME [--sha SHA] [--dir DIR]...

--dir: a directory searched for flaky.jsonl (the downloaded platform artifacts). --sha: also read the flaky.jsonl of every CircleCI job of
that commit (found through the commit's `ci/circleci: <job>` statuses). An open issue of the same title gets a comment with this run's link and
the failing output; otherwise a new issue is opened, and tools/probe/alerts_relay.py sends the new issue to the one alert watcher like a
"main is red" issue. Needs `gh` logged in with issues: write. A failed lookup is reported and never fails the run: it only reports flakes."""
import argparse, json, re, subprocess, sys, urllib.request
from pathlib import Path

PREFIX = "flaky test: "
CIRCLE_API = "https://circleci.com/api/v2"


def gh(*args, stdin=None):
    out = subprocess.run(["gh", *args], input=stdin, capture_output=True, text=True, timeout=60)
    if out.returncode != 0:
        raise OSError(f"gh {args[0]} {args[1]} exited {out.returncode}: {out.stderr.strip()[-200:]}")
    return out.stdout


def get(url):
    request = urllib.request.Request(url, headers={"user-agent": "paperboat-flaky-issues/1"})
    with urllib.request.urlopen(request, timeout=30) as res:
        return res.read().decode("utf-8", "replace")


def parse_lines(text, source):
    records = []
    for line in text.splitlines():
        try:
            record = json.loads(line)
        except ValueError:
            print(f"flaky issues: unreadable line in {source}", file=sys.stderr)
            continue
        if isinstance(record, dict) and isinstance(record.get("test"), str):
            records.append(record)
    return records


def directory_records(directories):
    return [r for d in directories for f in sorted(Path(d).rglob("flaky.jsonl")) for r in parse_lines(f.read_text(encoding="utf-8"), f)]


def circle_records(repo, sha, fetch=get, run_gh=gh):
    """The flaky.jsonl of every CircleCI job of the commit, through its workflow (the project slug is in the workflow's answer)."""
    statuses = json.loads(run_gh("api", f"repos/{repo}/commits/{sha}/status?per_page=100"))
    workflows = {m.group(1) for s in statuses.get("statuses", []) if s.get("context", "").startswith("ci/circleci")
                 for m in [re.search(r"/workflow/([0-9a-f-]{36})", s.get("target_url") or "")] if m}
    records = []
    for workflow in sorted(workflows):
        slug = json.loads(fetch(f"{CIRCLE_API}/workflow/{workflow}"))["project_slug"]
        for job in json.loads(fetch(f"{CIRCLE_API}/workflow/{workflow}/job")).get("items", []):
            if not job.get("job_number") or job.get("status") == "not_run":  # a job that never ran has a number and no artifacts (404)
                continue
            try:  # one job's lookup failing must not lose the flakes of the others
                artifacts = json.loads(fetch(f"{CIRCLE_API}/project/{slug}/{job['job_number']}/artifacts")).get("items", [])
                for artifact in artifacts:
                    if artifact.get("path", "").endswith("flaky.jsonl"):
                        records += parse_lines(fetch(artifact["url"]), f"CircleCI job {job['job_number']}")
            except (OSError, ValueError, KeyError) as err:
                print(f"flaky issues: CircleCI job {job['job_number']}: {err}", file=sys.stderr)
    return records


def body(record):
    output = str(record.get("output", "")).replace("~~~", "~ ~ ~")
    return (f"Failed, then passed on retry {record.get('attempts')} in {record.get('url')} (commit {record.get('commit')}).\n\n"
            f"The first failure's output (its last lines):\n\n~~~text\n{output}\n~~~\n")


def open_titled(repo, title, run_gh):
    """The open issues of exactly this title, oldest first. The list, not a search: search indexing lags."""
    listed = json.loads(run_gh("issue", "list", "--repo", repo, "--state", "open", "--json", "number,title", "--limit", "1000"))
    return sorted(i["number"] for i in listed if i.get("title") == title)


def create_once(repo, title, record, run_gh):
    """Creates the issue, then closes it again when another run opened the same title meanwhile: the lowest number stays. List and
    create are not atomic, so two runs that overlap both create; each then sees the other, and only the newer closes itself."""
    mine = int(run_gh("issue", "create", "--repo", repo, "--title", title, "--body-file", "-", stdin=body(record)).strip().rsplit("/", 1)[-1])
    older = [n for n in open_titled(repo, title, run_gh) if n < mine]
    if older:
        run_gh("issue", "close", str(mine), "--repo", repo, "--reason", "not planned", "--comment", f"Duplicate of #{older[0]}.")
        run_gh("issue", "comment", str(older[0]), "--repo", repo, "--body-file", "-", stdin=body(record))


def report(repo, records, run_gh=gh):
    """One issue (or one comment on the open one) per distinct test; returns the titles it reported."""
    done = []
    for record in records:
        title = PREFIX + record["test"]
        if title in done:
            continue
        try:
            issues = open_titled(repo, title, run_gh)
            for extra in issues[1:]:  # two runs that overlapped and both missed the other's issue: the older one stays
                run_gh("issue", "close", str(extra), "--repo", repo, "--reason", "not planned", "--comment", f"Duplicate of #{issues[0]}.")
            if issues:
                run_gh("issue", "comment", str(issues[0]), "--repo", repo, "--body-file", "-", stdin=body(record))
            else:
                create_once(repo, title, record, run_gh)
        except (OSError, ValueError, subprocess.SubprocessError) as err:
            print(f"flaky issues: {title}: {err}", file=sys.stderr)
            continue
        done.append(title)
    return done


def main(argv=None):
    parser = argparse.ArgumentParser()
    parser.add_argument("--repo", required=True)
    parser.add_argument("--sha")
    parser.add_argument("--dir", action="append", default=[])
    args = parser.parse_args(argv)
    records = directory_records(args.dir)
    if args.sha:
        try:
            records += circle_records(args.repo, args.sha)
        except (OSError, ValueError, KeyError, subprocess.SubprocessError) as err:  # the platform jobs' flakes are still reported
            print(f"flaky issues: could not read the CircleCI artifacts: {err}", file=sys.stderr)
    done = report(args.repo, records)
    print(f"flaky issues: {len(records)} flaky record(s), {len(done)} test(s) reported")
    return 0


if __name__ == "__main__":
    sys.exit(main())
