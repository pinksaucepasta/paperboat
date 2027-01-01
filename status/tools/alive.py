#!/usr/bin/env python3
"""Is the status service (status/) itself alive? Run once an hour by .github/workflows/status-alive.yml, the one watcher that does not run on it.

  STATUS_URL=https://... status/tools/alive.py --repo OWNER/NAME

It reads page.updated_at of the public /api/v2/status.json, which the service's cron writes every minute. Two bad answers a minute apart (none, or
older than an hour) open one GitHub issue, which GitHub mails once; the next good answer closes it. Needs `gh` with issues: write."""
import argparse, json, os, sys, time, urllib.request
from datetime import datetime, timezone
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "tools/ci"))
from flaky_issues import gh  # noqa: E402

TITLE = "status service is not answering"
OLD = 3600  # seconds


def age(url):
    """Seconds since the service's cron last ran; raises OSError or ValueError without a usable answer."""
    request = urllib.request.Request(url.rstrip("/") + "/api/v2/status.json", headers={"user-agent": "status-alive/1"})
    with urllib.request.urlopen(request, timeout=20) as res:
        at = datetime.fromisoformat(json.loads(res.read(100_000))["page"]["updated_at"].replace("Z", "+00:00"))
    return (datetime.now(timezone.utc) - at).total_seconds()


def alive(url, read=age, sleep=time.sleep):
    for attempt in range(2):
        if attempt:
            sleep(60)
        try:
            seconds = read(url)
            if seconds < OLD:
                return True
            print(f"its last run was {seconds / 60:.0f} minutes ago")
        except (OSError, ValueError, KeyError, TypeError, AttributeError) as err:
            print(f"no usable answer: {type(err).__name__}")
    return False


def report(repo, ok, run_gh=gh):
    # Only our own CI account's issues: the repository is public, and a stranger's issue of the same title must not keep ours from opening.
    listed = json.loads(run_gh("api", f"repos/{repo}/issues?state=open&creator=github-actions%5Bbot%5D&per_page=100", "--paginate", "--slurp"))
    mine = [i["number"] for page in listed for i in page if i["title"] == TITLE]
    if ok:
        for number in mine:
            run_gh("issue", "close", str(number), "--repo", repo, "--comment", "It answers again.")
    elif not mine:
        run_gh("issue", "create", "--repo", repo, "--title", TITLE, "--body",
               "The status service gave no answer, or its last run is more than an hour old. Until it is back it sends no problem mails: "
               "look at the machines and the site directly, then at the Worker and its daily limits. This issue closes itself.")


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--repo", required=True)
    args = parser.parse_args()
    ok = alive(os.environ["STATUS_URL"])
    print("the status service is", "alive" if ok else "not answering")
    report(args.repo, ok)


if __name__ == "__main__":
    sys.exit(main())
