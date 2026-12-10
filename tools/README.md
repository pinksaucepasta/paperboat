# tools/

Scripts that are not part of any shipped binary. This is the caller map: who runs each file.
"manual" means a person or an agent runs it by hand; **unreferenced** means no workflow, Makefile,
gate, hook, doc or other script names it. Add a row when you add a file.

## Gates and checks

| File | What | Called by |
|---|---|---|
| `gate.sh` | the regression gate (`make gate`) | `Makefile`, AGENTS.md; stubbed by `.github/tests/test_gate.py` |
| `check-shared-imports.sh` | `shared/` imports nothing from cli or relay | `gate.sh`, `ci-job.sh` |
| `check_domains.py`, `test_check_domains.py` | no hardcoded domains | `gate.sh`, `ci-job.sh policy` |
| `check_doc_links.py`, `check_doc_envvars.py` and their `test_*` | docs link and env-var lint | `gate.sh`; links also `ci-job.sh policy` |
| `check_duplicate_packages.py`, `check_migrations.py` and their `test_*` | duplicate-package guard, migration lint | `gate.sh` |
| `check_server_deployed.py`, `test_check_server_deployed.py` | warns when a client push is ahead of the deployed server | `gate.sh`, `release.yml` |
| `pr-checks.py`, `test_pr_checks.py` | fast and heavy PR checks | `hooks/pre-push`; the test in `ci-job.sh policy` |
| `skip-audit.py`, `skip-allowlist.txt`, `skip-baseline.txt` | a test skipped in every CI step fails the run | `ci-job.sh skip-audit`, `.github/tests/test_skip_audit.py` |
| `gotest-json.py` | `go test -json` to JUnit/JSONL for the sharded runs | `ci-job.sh`, `skip-audit.py` |
| `testwrapper.py`, `test_testwrapper.py`, `flaky_issues.py`, `test_flaky_issues.py` | `go test` that reruns a failed test alone (retry cap and time budget; a data race is never retried): a pass on retry is flaky and the run passes, a test that never passes fails it; `flaky_issues.py` opens one `flaky test: <name>` issue per flake (the alert relay sends it) | the workflows that run `go test`, `pr-checks.py`, `remote-test.sh`, `win-test.sh`, `cli-root-tests.sh`, `server/Makefile` (`TESTWRAP`); the test in `server-ci.yml` |
| `nightly.sh` | every fuzz target for a bounded time, and the Docker network-fault topology tests | `nightly.yml`; manual on a Linux test host (`--host`) |
| `cli-root-tests.sh` | cli tests that need root | `ci-job.sh` |
| `hooks/pre-push`, `hooks/test_pre_push.py` | gofmt and rollback checks here, go build and vet on a remote host ([below](#pre-push-hook)); the test compiles, so run it off oracle | `make hooks` installs it |

## Pre-push hook

`make hooks` once per clone sets `core.hooksPath` to `tools/hooks`. The path is relative, so each worktree runs
the hook of its own checkout. With an absolute path, every worktree runs the hook of that one checkout.

- **Local, on every push:** gofmt on the pushed Go files, and the rollback check (an exact revert of a file
  changed on `origin/main` in the last 48 hours needs a `Reverts:` trailer). A failure here uses no remote host.
- **Remote:** `go build` and `go vet` of the changed Go packages in the pushed commit (and the CLI docs test when
  `cli/cmd/pb` changed), run by `remote-test.sh <host> prepush`. A failed or unfinished run refuses the push.
  A module that passed with the same Go sources is not checked again.
- **Host:** `PB_PREPUSH_HOST=<name>` if set. Otherwise a `FREE` Linux host from `runner board` with at least
  30 minutes of lease left, then `pbvm2`, `pbvm3` or `hermes`. The run holds the board lock and never uses a host
  another lane holds. If a host cannot start the check, the hook tries the next one (up to 4). Without a board,
  set `PB_PREPUSH_HOST`.
- `PB_PREPUSH_SKIP=1` skips only the remote step and prints a warning (for a docs-only fix when no host is free;
  never push a tree you have not built). `PB_PREPUSH_CROSS=1` also builds the cli for darwin and windows.

## Running tests and pushing

| File | What | Called by |
|---|---|---|
| `ci-job.sh` | every CI check, written once: the Linux jobs of `.circleci/config.yml` and the macOS and Windows jobs of `test.yml` call it | CircleCI, `test.yml` |
| `ci_gate.py`, `test_ci_gate.py` | the `CI` check of a commit: waits for every CircleCI job | `test.yml` |
| `ci-test.sh`, `circle-test.sh` | the committed HEAD on CI: the full suite (CircleCI and GitHub) or a narrowed job | manual (AGENTS.md); `.github/tests/test_ci_test.py` |
| `remote-test.sh` | one module's tests on a spare host | manual (AGENTS.md) |
| `go-ensure.sh`, `verify-go-version.sh` | the one Go release (`.go-version`): `go-ensure.sh` prints the bin directory of exactly that Go (the one on PATH, else downloaded once into `~/.local/go<version>`, sha256-checked; `--check` fails when PATH's go differs); `verify-go-version.sh` fails when a go.mod, Dockerfile or release doc names another | `remote-test.sh`, `win-test.sh`, `ci-job.sh`, `cli-root-tests.sh`, `nightly.sh`, `skew_run.sh`, `verify-static-analysis.sh`, `gate.sh`, `linuxpool.yml` |
| `win-test.sh` | cli/shared Go tests on Windows as a normal user's session runs them (unelevated token, elevated pass, ran-check) | `test.yml` (platform job); `win-remote-test.sh` |
| `win-remote-test.sh` | one module's Windows tests on a Windows test machine, in the console session (not the SSH logon) | manual (device-smoke README) |
| `push.sh`, `test_push.py` | the shared-branch push path. From a `batch/*` branch it also pushes the pushed commit to `ci/<branch with / as ->-<sha>`, which starts the full CI (CircleCI `test` and `test.yml`, neither runs on `batch/*`) and prints the `ci/circleci: gate` status command: merge a lane SHA only when both are green on it | manual (AGENTS.md); test in `ci-job.sh policy` |
| `build-slot.sh` | fair queue for compiles on the shared build host | manual |
| `perfdb.sh` | prints the isolated PostgreSQL DSN for the performance budgets | manual; named by `gate.sh` |

## Repository, release and live deploys

| File | What | Called by |
|---|---|---|
| `branch-protection.sh`, `branch-protection.json`, `merge-queue.json` | the required-checks and merge-queue rule | manual (repo admin); `deploy/README.md` cites the json |
| `verify-main-protection.py` | checks the rule on GitHub | **unreferenced** |
| `sentry-release.py` | creates a Sentry release and deploy | manual (`cli/docs/release-deployment.md`) |
| `test_sentry_release.py` | its tests | **unreferenced**: `python3 tools/test_sentry_release.py` |
| `release-version.sh` | release version format check | `release.yml` |
| `console-prod.sh` | production console deploy (build: the `console-build` action of `release.yml` on a GitHub runner); `PB_CONSOLE_COMMIT` builds a given commit | the release script (`release.sh`, outside the repo), manual; `deploy/console-host/`, `deploy/paperboat-console.service` mention it |
| `console-sourcemaps.sh` | uploads the console build's browser source maps to GlitchTip under its commit, then removes them from the build (token file `PB_GLITCHTIP_TOKEN_FILE`, default `~/.config/glitchtip/token`) | `console-prod.sh` |

## Device qualification (manual, on test machines)

| File | What | Called by |
|---|---|---|
| `fresh-host.sh` | sourced: a throwaway systemd container | the `qualify-*.sh` scripts, `helper/deploy/qualify-fresh-host.sh` |
| `qualify-full-disk.sh`, `qualify-logout-survival.sh`, `qualify-pb-installer.sh`, `qualify-revoked-machine.sh`, `qualify-ssh-trust-host.sh`, `qualify-uninstall-inventory.sh` | one scenario each, repeatable on a fresh host | **unreferenced** by code; run by hand |
| `progress.py`, `test_progress.py` | renders `CHECKLIST.md` as a progress page | **unreferenced**; goes away with `CHECKLIST.md` |

## Directories

| Directory | What | Called by |
|---|---|---|
| `device-smoke/` | the device suite and its unit tests | `make smoke`, `ci-job.sh smoke`, `release.yml` (final-recheck); see its README |
| `quick-update/` | parallel feature runs after a build | `release.yml` (quick-update), `gate.sh` |
| `probe/` | production canary and console probes | `ci-job.sh policy`, `deploy/*canary*` units, `deploy/staging.py` |
| `e2e/` | core end-to-end (`TestE2ECore`) | `ci-job.sh e2e` |
| `loadtest/` | scale and failover runs | manual; cited by `server/internal/app/load_postgres_test.go` and `device-smoke/perf_budgets.py` |
| `compat/` | decodes upgrade artifacts with an older release | manual; named by a comment in `server/internal/peersessions/compat_emit_test.go`; its tests are **unreferenced** |

## Device smoke results

`device-smoke/results/` holds the receipts of device runs. They are local files, ignored by git,
and name private test machines, so they never ship. Readers:

- `gate.sh` takes them as the regression baseline for pushes that touch `cli/`, `relay/` or
  `shared/`. Without that directory the step is skipped and says so. To share receipts between
  worktrees, symlink `tools/device-smoke/results` to one directory.
- `device-smoke/green_list.py` (checks that ever passed), `last_green.py` and `release_run.py`
  read the same directory (`last_green.py` also takes `--results-dir`).
- `smoke.sh` and the other device scripts write there; the final-recheck run of `release.yml` uploads its own
  `final-recheck-*` files as CI artifacts.
