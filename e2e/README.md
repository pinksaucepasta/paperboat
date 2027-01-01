# Paperboat end-to-end walk

Walks the product as a user would: install, pair, terminal, tunnels, files, teams and updates, on Linux, macOS and
Windows, against a running server. CI does not run the walk, because it needs real machines. CI runs only its self-tests,
in the `policy` job. `server/ee/e2e/multi` is something else: three server instances with one killed, run by CI on every
push.

```sh
cp e2e/machines.example.tsv e2e/machines.tsv     # name your machines: the suite installs and removes Paperboat on them
export E2E_CONSOLE_ORIGIN=... E2E_API_URL=... E2E_EGRESS_ECHO_URL=...
python3 -m e2e run --tests G-12 --platforms linux --copies 1
```

## What it is

One module under `suites/golden/` holds one row (`G-01`, ...): what a user does and what must be true afterwards.
`python3 -m e2e list` prints every row with its platforms, time limit and assertions. A row runs as a *cell* (row,
platform, copy) with its own throwaway account, and ends as one of:

- **PASS**: every assertion held.
- **FAIL**: the product did not do what the row says.
- **SETUP-FAIL**: the row never got a fair chance (no free machine, a missing setting, a broken fixture).

Cleanup runs `pb uninstall` on every machine `pb` was installed on and fails the cell when anything is left behind.

## How it works

The computer you run it on only orchestrates, over SSH. `pb`, builds and browsers run on the machines in the list.

**The machine list** (`E2E_MACHINES`, default `e2e/machines.tsv`, ignored by git) has one machine per line:
`name ssh-alias linux|macos|windows [reboot]`. A cell holds a file lock on each machine it uses, so parallel cells never
share one, and a lock goes with its process. A machine that is not in the list is never touched.

> **The suite installs, reconfigures and removes Paperboat on every listed machine**, restarts services, cuts networks
> and creates users. List throwaway machines only, never your own computer.

A listed machine needs SSH with a key, administrator rights without a password (`sudo -n`, or an administrator on
Windows) and Python 3.8 or later. Linux machines also need systemd and, for several rows, Docker; one with Node and npm
serves as the browser runner. A cell may hold several Linux machines at once; `python3 -m e2e plan` says how many the
largest needs. Only a line marked `reboot` is ever rebooted.

**Build under test.** By default the published release of the tip of `origin/main` is downloaded and its signature
checked; no compiler is needed. `E2E_BUILD_SOURCE=compile` builds that commit on a listed Linux machine with Go.

**Evidence** is kept under `E2E_RUNS/<run>/<row>/<platform>/<copy>/`: `result.json`, `transcript.log` and, when the cell
did not pass, `evidence/` with service logs, `pb doctor` and screenshots. `pb`'s logs are saved before anything removes
them. Text is redacted.

## Run it

Needed on this computer: a git checkout with `origin/main`, a current Python 3 and `ssh`. No packages to install.

```sh
python3 -m e2e list                                        # rows, platforms, limits, assertions
python3 -m e2e plan --copies 1                             # cells, hours and machines needed
python3 -m e2e run --tests G-12,G-13 --platforms linux --copies 3 --jobs 4
python3 -m e2e run --grouped --platforms macos --copies 1  # rows that can share one fixture run in one cell
python3 -m e2e report <run directory>
python3 -m e2e rerun <run id>                              # the cells that did not pass, as a new attempt
python3 -m e2e run --tests G-12 --break G-12:daemon-stopped --platforms linux --copies 1    # must FAIL
```

A group passes only when every copy passes. A rerun never turns a FAIL into a PASS; it clears a SETUP-FAIL only.
A throwaway account that could not be deleted is named in the result; delete it with
`python3 -m e2e.tools.delete_account <ref>`.

## Test it

```sh
python3 -m unittest discover -s e2e/selftests -t .         # the harness must never report a false PASS
python3 -m unittest discover -s e2e/checks -p 'test_*.py'  # the scripts that run on the machines
```

Neither touches a machine.

**Writing a row.** Declare it with `@golden(id, title=..., platforms=..., asserts=[...], timeout=..., needs=[...],
breaks={...})` and add its kind to `core/plan.py`. `t.account()`, `t.machine(account, role)`, `t.device(role)`,
`t.team()` and `t.browser()` give the fixtures; put anything that is not the behaviour under test in `t.setup(...)`,
assert with `t.check`, `t.equal` and `t.wait_until`, and register cleanups with `t.cleanup`. A `breaks` switch breaks
the product's condition, never the expected value. Register secrets with `t.secret` and pass them on stdin or in mode
0600 files, never as arguments.

## Settings

All from the environment. A row that lacks a setting ends SETUP-FAIL and names it. The public addresses users are given
(install, release, marketing and docs) come from `published.json`.

| Setting | What it is | Needed for |
|---|---|---|
| `E2E_CONSOLE_ORIGIN`, `E2E_API_URL` | the console and API of the server under test | every run |
| `E2E_EGRESS_ECHO_URL` | a URL answering with the caller's public address; paces sign-ups | every run |
| `E2E_MACHINES`, `E2E_RUNS` | machine list, run directory (default `~/e2e-runs`) | optional |
| `E2E_MAIL_URL`, `E2E_MAIL_CRED`, `E2E_MAIL_DOMAIN` | your Mailpit for sign-up codes (`user=` and `password=` lines); unset: mail.tm | optional |
| `E2E_BUILD_SHA`, `E2E_BUILD_REF`, `E2E_BUILD_SOURCE` | pin the commit, allow it from a branch, `release` or `compile` | optional |
| `E2E_INSTALL_URL`, `E2E_RELEASE_ORIGIN`, `E2E_RELEASE_REPO`, `E2E_MARKETING_ORIGIN`, `E2E_DOCS_URL`, `E2E_SUPPORT_MAILTO` | override `published.json` | optional |
| `E2E_QUEUE_WAIT`, `E2E_SIGNUP_SLOTS`, `E2E_SIGNUP_SPACING`, `E2E_CONSOLE_SKEW=record` | waiting and pacing; run with an older console and say so | optional |
| `E2E_REBOOT_HOSTS=1` | prefer `reboot` machines for rows that reboot | reboot rows |
| `E2E_SERVER_TOOL`, `E2E_SERVER_EDGES` | your program that prints server logs (`server-logs`, `edge-logs`, `tracker-events`) and reads its database (`sql -c`), and its edge names | logs in evidence, plan loss rows |
| `E2E_RELEASE_CONFIG` | your release file naming regions and edge hosts | edge restart and edge cut rows |
| `E2E_OPERATOR_CRED` | mode 600 file: operator email, password and authenticator key | update floor row |
| `E2E_SMOKE_TEAM`, `E2E_SSO_TEAM`, `E2E_SMOKE_OPERATOR_STATE`, `E2E_SMOKE_MEMBER_STATE` | standing teams and saved console sessions | team rows |
| `E2E_SSO_FIXTURE`, `E2E_SSO_STATE`, `E2E_KEYCLOAK_IMAGE` | Keycloak realm directory for the test identity provider | SSO rows |
| `E2E_GITHUB_FIXTURE_STATE`, `E2E_GITHUB_CONFIG_REPO`, `E2E_GITHUB_CONFIG_SLUG`, `E2E_GITHUB_OTHER_REPO` | a GitHub-connected account and its repositories | config repository rows |
| `E2E_G32_EU_HOSTS`, `E2E_G32_US_HOSTS`, `E2E_G32_EU_NODE`, `E2E_G32_US_NODE`, `E2E_G32_EU_REGION`, `E2E_G32_US_REGION` | listed machines per region and that region's relay node | two-region row |
| `E2E_STRIPE_SANDBOX_HOST`, `E2E_STRIPE_SANDBOX_KEY_FILE` | SSH host holding a Stripe sandbox key, and its path there | billing rows |
| `SMOKE_DATABASE_HOST` | SSH host of the server's database | billing rows |
| `SMOKE_FIXTURE_HOST` | SSH host with Docker for throwaway containers | team and recipe rows |
| `SMOKE_PW_CHROMIUM`, `SMOKE_PW_MODULE` | Chromium and `playwright-core` on this computer | billing rows |
| `E2E_S3_FIXTURE_HOST`, `E2E_S3_FIXTURE_NAME`, `E2E_S3_FIXTURE_LEGO`, `E2E_S3_FIXTURE_STATE`, `E2E_S3_IMAGE`, `E2E_FIXTURES_URL`, `E2E_FIXTURES_TOKEN_FILE` | an S3 store with a real certificate | bucket rows |
| `PB_DEV_SENTRY_DSN_FILE` | error tracker DSN for compiled builds | optional |

## Layout

| Path | What |
|---|---|
| `core/` | verdicts, row metadata, the `t` context, the runner, planning, the machine list |
| `platforms/` | one driver per platform: Linux, macOS, Windows, stock containers |
| `fixtures/` | build under test, machine claims, accounts, teams, browser, server logs |
| `suites/golden/` | one module per row, and the browser page drivers |
| `checks/` | scripts the rows run on the machines and on this computer, with their tests |
| `selftests/` | tests of the harness |
| `tools/` | delete a left-over account, measure step times |

## Licence

MIT, see [LICENSE](../LICENSE).
