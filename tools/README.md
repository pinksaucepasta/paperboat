# tools

Scripts that several packages or the whole repository use. What one package needs is in that package's own `tools/`.
Each script says at its top what it does and how to run it. Python scripts with logic have a `test_*.py` beside them; the
browser scripts and most shell scripts are exercised only by the job that runs them. Python files are `snake_case`, shell
and JavaScript files `kebab-case`.

| Path | What | Used by |
|---|---|---|
| `ci/job.sh` | every CI check, written once: `tools/ci/job.sh <job>` | CircleCI, GitHub Actions |
| `ci/changes.py`, `ci/reuse.py`, `ci/shards.py`, `ci/gate.py` | which jobs run, which reuse an earlier result, how they are split, and whether all passed | CI |
| `ci/testwrapper.py`, `ci/gotest_json.py`, `ci/flaky_issues.py`, `ci/skip_audit.py` | `go test` with one retry, an issue for each flaky test, and a failure when a test ran nowhere | CI |
| `ci/web-*`, `ci/core-web-pages.mjs` | the console and admin panel in a browser: every page, loading states, pictures of two commits | CI |
| `ci/options.py` | the settings of a Linux job started by hand | `.circleci/continue.yml`, `test.yml` |
| `ci/pg-test-exec.sh` | a fresh database for each Go test package | CI, `make test` |
| `ci/nightly.sh`, `ci/windows-test.sh` | fuzzing and network faults; the Go tests on Windows | GitHub Actions |
| `checks/` | repository layout, source policy, static analysis, licences, vulnerabilities, documentation, hardcoded domains | CI |
| [`release/`](release/README.md) | the release: version, rehearsal, the deploy to our servers step by step, publishing | `release.yml`, by hand |
| `browser-files/run.sh` | times file transfers and key echoes between a browser and a machine, through an edge | by hand, on a throwaway Linux machine |
| `dev/go-ensure.sh` | the Go release in `.go-version`, downloaded once if it is missing | everything that runs Go |
| `dev/dev-check.sh` | `make dev` and `make start` from the first start to the reset | `tools/ci/job.sh dev` |
| `public_tree.py` | writes the tree of a commit as a new repository without history | by hand |
| `hooks/` | git hooks: formatting before a commit, formatting and source policy before a push | `make hooks` |

## Licence

MIT, see [LICENSE](../LICENSE).

## Who runs the Linux tests

CircleCI or GitHub's machines, for pushes and the merge queue. To switch, set the repository variable `LINUX_TESTS` to `circleci`, or remove
it for GitHub's machines. That counts from the next run, and nothing else changes: job names, shards, steps (`ci/job.sh`), reused results and
the `CI` check are the same. The night runs them on GitHub's machines either way, so that side is proved every day.

A new Linux job goes into `.circleci/continue.yml` and into `LINUX_JOBS` in `ci/reuse.py`; `ci/test_circle.py` fails when they differ. CircleCI
cannot read the variable: without it, a project that is still connected there goes on testing every push too.
