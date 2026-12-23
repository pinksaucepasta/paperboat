#!/usr/bin/env python3
"""A macOS or Windows job of test.yml that GitHub never gave a machine runs on our second GitHub account instead.

GitHub limits hosted machines per account. A job it finds no machine for ends `cancelled`, with no runner and the annotation "The job was not
acquired by Runner of type hosted" (2026-12-21, `package darwin-arm64` twice). A job that got a machine is never retried here: its result stands.

  tools/ci_second_account.py --repo R --sha S --run-id ID    # the `CI` job of test.yml: runs those jobs there, waits, prints `<job id>=success`
                                                             # for every job of test.yml whose missing results all passed ($GITHUB_OUTPUT)

What ties a result to the commit: the job is pushed to the second account's public repository as a commit that holds one file, a workflow with
exactly this job's steps from test.yml at S, checking out S of this repository. That commit's id is a hash of the job, S, our run and its
attempt, so every reader (`passed`: the gate and tools/ci_reuse.py record) computes the id again and accepts only the run of that id: a result
for another commit, job or run has another id and is not found.
The second repository is public: a job that uses a secret, a variable or a token is refused, so tests and unsigned builds are all that run there.
SECOND_ACCOUNT_KEY is the private half of a deploy key that can write to that one repository and nothing else."""
import argparse, json, os, re, subprocess, sys, tempfile, time

import ci_gate

REPO = "pujan-modha/pb-runners"
PLATFORMS = ("macos-", "windows-")
NOT_ACQUIRED = "not acquired by Runner"
FORBIDDEN = re.compile(r"\b(secrets|vars|needs)\b\s*[.\[]|github\.(token|sha|ref|repository)")
GITHUB_HOST_KEY = "github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl"  # api.github.com/meta


def git(*args, stdin=None, env=None):
    return subprocess.run(["git", *args], input=stdin, capture_output=True, text=True, check=True, timeout=120, env={**os.environ, **(env or {})}).stdout.strip()


def run_jobs(repo, run_id, fetch):
    return [j for page in ci_gate.pages(fetch(f"repos/{repo}/actions/runs/{run_id}/jobs?per_page=100")) for j in page.get("jobs", [])]


def unacquired(repo, jobs, fetch):
    """The macOS and Windows jobs GitHub gave no machine (not the ones a cancelled run took back)."""
    def annotated(job):
        notes = [n for page in ci_gate.pages(fetch(f"repos/{repo}/check-runs/{job['id']}/annotations")) for n in page]
        return any(NOT_ACQUIRED in (n.get("message") or "") for n in notes)
    return [j for j in jobs if j.get("conclusion") == "cancelled" and not j.get("runner_id") and not j.get("steps")
            and (j.get("labels") or [""])[0].startswith(PLATFORMS) and annotated(j)]


def job_spec(text, job):
    """(job id, its definition for this one machine) of the job a run calls `job["name"]`, from the text of test.yml."""
    import yaml  # here: the CircleCI jobs that import ci_reuse have none
    for job_id, spec in yaml.safe_load(text)["jobs"].items():
        parts = re.split(r"\$\{\{ matrix\.(\w+) \}\}", spec.get("name", job_id))  # text, matrix key, text, ...
        found = re.fullmatch("".join(f"(?P<{p}>\\S+)" if i % 2 else re.escape(p) for i, p in enumerate(parts)), job["name"])
        if found:
            matrix = found.groupdict()
            runs_on = re.fullmatch(r"\$\{\{ matrix\.(\w+) \}\}", spec["runs-on"])
            if runs_on:
                matrix[runs_on[1]] = job["labels"][0]
            spec = {k: v for k, v in spec.items() if k not in ("needs", "if", "strategy")}
            return job_id, {**spec, **({"strategy": {"matrix": {"include": [matrix]}}} if matrix else {})}
    raise ValueError(f"test.yml has no job named {job['name']!r}")


def workflow(text, repo, sha, job):
    """The whole workflow file (JSON is YAML) that runs `job` of `repo` at `sha`; it names our run and attempt."""
    job_id, spec = job_spec(text, job)
    if FORBIDDEN.search(json.dumps(spec)):
        raise ValueError(f"{job['name']} reads a secret, a variable or this repository's context: it cannot run in a public repository")
    checkouts = 0
    for step in spec["steps"]:
        if step.get("uses", "").startswith("actions/checkout@"):
            step["with"] = {**step.get("with", {}), "repository": repo, "ref": sha}
            checkouts += 1
        if "run" in step:  # the runner sets GITHUB_SHA to the second repository's commit
            step["run"] = (f"$env:GITHUB_SHA = '{sha}'\n" if step.get("shell") in ("pwsh", "powershell") else f"export GITHUB_SHA={sha}\n") + step["run"]
    if checkouts != 1:
        raise ValueError(f"{job['name']} has {checkouts} checkout steps, not one")
    return json.dumps({"name": job["name"], "run-name": f"{job['name']} of {sha} for {repo} run {job['run_id']} attempt {job['run_attempt']}",
                       "on": "push", "permissions": {"contents": "read"}, "jobs": {job_id: spec}}, indent=1) + "\n"


def commit(content):
    """The id of the parentless commit that holds only this workflow: the same content always gives the same id."""
    entry = f"100644 blob {git('hash-object', '-w', '--stdin', stdin=content)}\tsecond-account.yml\n"
    for name in ("workflows", ".github"):
        entry = f"040000 tree {git('mktree', stdin=entry)}\t{name}\n"
    who = {f"GIT_{role}_{key}": value for role in ("AUTHOR", "COMMITTER")
           for key, value in (("NAME", "paperboat CI"), ("EMAIL", "ci@example.test"), ("DATE", "2000-01-01T00:00:00Z"))}
    return git("commit-tree", git("mktree", stdin=entry), "-m", json.loads(content)["run-name"], env=who)


def commits(repo, sha, jobs, fetch):
    """[(job, commit id)] of the jobs GitHub gave no machine; ValueError for one that may not run elsewhere."""
    missing = unacquired(repo, jobs, fetch)
    text = git("show", f"{sha}:.github/workflows/test.yml") if missing else ""
    return [(job, commit(workflow(text, repo, sha, job))) for job in missing]


def result(commit_id, fetch):
    """'success' | another conclusion | 'pending' | 'missing': the second account's push run of exactly this commit."""
    runs = [r for page in ci_gate.pages(fetch(f"repos/{REPO}/actions/runs?head_sha={commit_id}&event=push&per_page=100")) for r in page.get("workflow_runs", [])
            if r.get("head_sha") == commit_id and r.get("event") == "push"]
    if not runs:
        return "missing"
    newest = max(runs, key=lambda r: r["id"])
    return newest.get("conclusion") or "failure" if newest.get("status") == "completed" else "pending"


def passed(repo, sha, jobs, fetch=ci_gate.gh):
    """{job name: 'success'} of the jobs of our run (`jobs`, run_jobs) that got no machine here and passed on the second account for `sha`."""
    return {job["name"]: "success" for job, commit_id in commits(repo, sha, jobs, fetch) if result(commit_id, fetch) == "success"}


def push(*refspecs):
    with tempfile.TemporaryDirectory() as directory:
        for name, text in (("key", os.environ["SECOND_ACCOUNT_KEY"].strip() + "\n"), ("known", GITHUB_HOST_KEY + "\n")):
            with open(os.open(f"{directory}/{name}", os.O_WRONLY | os.O_CREAT, 0o600), "w") as out:
                out.write(text)
        git("push", "--no-verify", f"git@github.com:{REPO}.git", *refspecs, env={"GIT_SSH_COMMAND":  # no hook: these commits hold no code of ours
            f"ssh -F /dev/null -i {directory}/key -o IdentitiesOnly=yes -o BatchMode=yes -o UserKnownHostsFile={directory}/known -o StrictHostKeyChecking=yes"})


def verdicts(text, jobs, results):
    """{job id of test.yml: 'success'} for the ids with a job GitHub gave no machine, once every job of that id passed here or there."""
    states = {}
    for job in jobs:
        if job.get("conclusion") == "skipped":  # a reused group: its matrix was never filled in, so its name is still the template
            continue
        states.setdefault(job_spec(text, job)[0], {})[job["name"]] = results.get(job["name"], job.get("conclusion"))
    return {job_id: "success" for job_id, found in states.items() if found.keys() & results.keys() and set(found.values()) == {"success"}}


def main(argv=None, fetch=ci_gate.gh, now=time.monotonic, sleep=time.sleep):
    parser = argparse.ArgumentParser()
    for name in ("--repo", "--sha", "--run-id"):
        parser.add_argument(name, required=True)
    parser.add_argument("--timeout", type=int, default=7200)  # its queue there (GitHub gives up after 15 min) and test.yml's longest job, 90 min
    args = parser.parse_args(argv)
    jobs = run_jobs(args.repo, args.run_id, fetch)
    wanted = commits(args.repo, args.sha, jobs, fetch)
    if not wanted:
        print("second account: every macOS and Windows job got a machine here", file=sys.stderr)
        return 0
    branch = lambda commit_id: f"refs/heads/ci/{commit_id}"
    push(*(f"{commit_id}:{branch(commit_id)}" for _, commit_id in wanted))
    begin, states = now(), {}
    while True:
        for job, commit_id in wanted:
            try:
                state = result(commit_id, fetch)
            except (OSError, ValueError, subprocess.SubprocessError) as error:  # a failed poll is retried until the timeout
                state = f"pending ({error})"
            if states.get(job["name"]) != state:
                print(f"second account: {job['name']} (no machine here): {state}, https://github.com/{REPO}/actions?query=branch:ci/{commit_id}", file=sys.stderr, flush=True)
            states[job["name"]] = state
        if not any(s.startswith(("pending", "missing")) for s in states.values()) or now() - begin >= args.timeout:
            break
        sleep(30)
    try:
        push(*(f":{branch(commit_id)}" for _, commit_id in wanted))  # the runs stay; the branches only started them
    except subprocess.SubprocessError as error:
        print(f"::warning::second account: could not delete the branches: {error}", file=sys.stderr)
    text = git("show", f"{args.sha}:.github/workflows/test.yml")
    for job_id, state in verdicts(text, jobs, states).items():
        print(f"{job_id}={state}")
    return 0  # the gate decides: a job that passed nowhere keeps its `cancelled`


if __name__ == "__main__":
    sys.exit(main())
