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
| `testwrapper.py`, `test_testwrapper.py`, `flaky_issues.py`, `test_flaky_issues.py` | `go test` that reruns a failed test alone (retry cap and time budget; a data race is never retried): the run fails either way, the rerun only tells a test that fails sometimes (flaky) from one that always fails; `flaky_issues.py` opens one `flaky test: <name>` issue per flake (the alert relay sends it) | the workflows that run `go test`, `pr-checks.py`, `remote-test.sh`, `win-test.sh`, `cli-root-tests.sh`, `server/Makefile` (`TESTWRAP`); the test in `server-ci.yml` |
| `nightly.sh` | every fuzz target for a bounded time, and the Docker network-fault topology tests | `nightly.yml`; manual on a Linux test host (`--host`) |
| `cli-root-tests.sh` | cli tests that need root | `ci-job.sh` |
| `hooks/pre-push`, `hooks/test_pre_push.py` | gofmt and rollback checks here; build, vet, lint and generated files on a CircleCI job started for the push ([below](#pre-push-hook)); the test compiles, so run it off oracle (`ci-job.sh policy` runs it) | `make hooks` installs it |

## Pre-push hook

`make hooks` once per clone sets `core.hooksPath` to `tools/hooks`. The path is relative, so each worktree runs
the hook of its own checkout. With an absolute path, every worktree runs the hook of that one checkout.

- **Local, on every push:** gofmt on the pushed Go files, and the rollback check (an exact revert of a file
  changed on `origin/main` in the last 48 hours needs a `Reverts:` trailer). A failure here starts no CI job.
- **Local, web files:** Prettier and ESLint on the pushed files of `console`, `admin`, `packages/ui`, `marketing` and
  `status`, each with its own settings, on the content as committed (`hooks/web-check.mjs`; needs `bun install`, builds
  nothing). The refusal names the command: `cd <workspace> && bun run format`.
- **CI:** `go build`, `go vet` and staticcheck (`verify-static-analysis.sh <module> <dir>...`: CI's version, rules and
  platforms) of the changed Go packages in the pushed commit, and the CLI docs test when `cli/cmd/pb` changed. The
  generated files are made again and compared when the push changed one of their inputs: the error words, sqlc's
  database code, the OpenAPI types of console and admin (`GENERATED` in the hook). Each check prints its seconds.
  The hook starts a CircleCI job of its own for each push (`circle-test.sh prepush`: the
  pushed commit goes to a throwaway `ci/` branch, one pipeline runs `ci-job.sh prepush`, the branch is deleted when
  it ends), so parallel pushes never queue behind each other and nothing stays up afterwards. It never runs on
  pbvm2, pbvm3 or oracle. A failed or unfinished run (40 min limit) refuses the push and prints the
  CircleCI job link. What passed with the same sources is not checked again.
- **`ci/**` branches** skip the CI step only: the full CI checks the same commit minutes later. The local checks above
  run for them as for every other branch.
- **Own host:** `PB_PREPUSH_HOST=<name>` runs the same check on that Linux host through `remote-test.sh`
  (it holds the host's runner-board lock) instead of CI, without the generated files.
- `PB_PREPUSH_SKIP=1` skips only the CI step and prints a warning (for a docs-only fix when CI is down;
  never push a tree you have not built). `PB_PREPUSH_CROSS=1` also builds the cli for darwin and windows.

## Running tests and pushing

| File | What | Called by |
|---|---|---|
| `ci-job.sh` | every CI check, written once: the Linux jobs of `.circleci/config.yml` and the macOS and Windows jobs of `test.yml` call it | CircleCI, `test.yml` |
| `ci_gate.py`, `test_ci_gate.py` | the `CI` check of a commit: waits for every CircleCI job. Every push of a `batch/**` lane branch starts the full CircleCI `test` workflow and `test.yml`: a lane SHA is green only when `ci/circleci: gate` and `test.yml` are green on that SHA | `test.yml` |
| `ci_second_account.py`, `test_ci_second_account.py` | a macOS or Windows job of `test.yml` that GitHub gave no machine ("not acquired by Runner") runs on the second GitHub account's public runner repository, for the same commit; its result counts in the `CI` job and in the reuse records only for exactly that job, commit, run and attempt. It pushes with the repository secret `SECOND_ACCOUNT_KEY`, a deploy key that can write to that one repository. No secret goes there: a job that reads one is refused. The pool hosts (`macpool`, `winpool`) need the tunnel secret and are not started by it | `test.yml` (`CI`), `ci_reuse.py record` |
| `ci_reuse.py`, `test_ci_reuse.py` | result reuse: a job group (cli, server, e2e, the macOS/Windows jobs, the package builds) whose inputs (a hash of the tree without the modules it cannot read) were green on an earlier commit is not run again; a group's key leaves out the `*_test.go` files of the modules it does not run tests of (`TESTS`), so a test-only change reruns only the groups that run those tests; a group that only builds binaries (e2e, e2e-multi, smoke, package, edge's drain binary, console, mobile) is keyed by the Go source its builds compile (`PACKAGE_KEYS`, `go list -deps`: a `*.go` file no build compiles is no input) and by module when that listing fails; the keys are made once per commit by the job that plans the run (CircleCI `setup`, `changes` of `test.yml` and `mobile.yml`) and handed to the jobs (`reuse_keys`, `REUSE_KEYS`), which only ask git for the ref: no plan, no reuse; green groups are recorded as the refs `refs/ci-green/<group>/<key>` by the `CI` job (the `mobile` group, whose workflow `mobile.yml` is its own, by that workflow's `record` job). The tests check the table against `go.mod`, the paths each module reads and `continue.yml`. `ci-shard-circle.py` holds the measured e2e cell seconds | CircleCI (`hit`, second step of every job), `test.yml` (`changes`, `CI`) |
| `ci-test.sh`, `circle-test.sh` | the committed HEAD on CI: the full suite (CircleCI and GitHub) or a narrowed job | manual (AGENTS.md); `.github/tests/test_ci_test.py` |
| `remote-test.sh` | one module's tests on a spare host | manual (AGENTS.md) |
| `go-ensure.sh`, `verify-go-version.sh` | the one Go release (`.go-version`): `go-ensure.sh` prints the bin directory of exactly that Go (the one on PATH, else downloaded once into `~/.local/go<version>`, sha256-checked; `--check` fails when PATH's go differs); `verify-go-version.sh` fails when a go.mod, Dockerfile or release doc names another | `remote-test.sh`, `win-test.sh`, `ci-job.sh`, `cli-root-tests.sh`, `nightly.sh`, `skew_run.sh`, `verify-static-analysis.sh`, `gate.sh`, `linuxpool.yml` |
| `win-test.sh` | cli/shared Go tests on Windows as a normal user's session runs them (unelevated token, elevated pass, ran-check) | `test.yml` (platform job); `win-remote-test.sh` |
| `win-remote-test.sh` | one module's Windows tests on a Windows test machine, in the console session (not the SSH logon) | manual (device-smoke README) |
| `push.sh`, `test_push.py` | the shared-branch push path | manual (AGENTS.md); test in `ci-job.sh policy` |
| `build-slot.sh` | fair queue for compiles on the shared build host | manual |
| `perfdb.sh` | prints the isolated PostgreSQL DSN for the performance budgets | manual; named by `gate.sh` |

## Repository, release and live deploys

| File | What | Called by |
|---|---|---|
| `branch-protection.sh`, `branch-protection.json`, `merge-queue.json` | the required-checks and merge-queue rule | manual (repo admin); `deploy/README.md` cites the json |
| `verify-main-protection.py` | checks the rule on GitHub | **unreferenced** |
| `release-version.sh` | release version format check | `release.yml` |
| `console-prod.sh` | production console deploy (build: the `console-build` action of `release.yml` on a GitHub runner); `PB_CONSOLE_COMMIT` builds a given commit | the release script (`release.sh`, outside the repo), manual; `deploy/console-host/`, `deploy/paperboat-console.service` mention it |
| `console-sourcemaps.sh` | uploads the console build's browser source maps to GlitchTip under its commit, then removes them from the build (token file `PB_GLITCHTIP_TOKEN_FILE`, default `~/.config/glitchtip/token`). With `PB_SOURCEMAP_KEEP=<dir>` it uploads nothing and keeps scripts and maps in `<dir>`: the image builds do this and keep them in the image under `/app/sourcemaps`, where `pbh` takes them for the tracker it runs; after `docker cp`, `console-sourcemaps.sh <dir> . <commit>` uploads them to another one | `console-prod.sh`, `console/Dockerfile`, `admin/Dockerfile` |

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
| `probe/` | production canary and console probes | `ci-job.sh policy`, `deploy/*canary*` units |
| `e2e/` | core end-to-end (`TestE2ECore`) | `ci-job.sh e2e` |
| `loadtest/` | scale and failover runs; `link_timing.py`: how long a link takes to work, stop and come back | manual (`link_timing.py` also in CI by hand: `TestE2ELinkTiming`); cited by `server/ee/e2e/load_postgres_test.go` and `device-smoke/perf_budgets.py` |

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
