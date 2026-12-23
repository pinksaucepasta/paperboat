# Device smoke

Copy [targets.example.json](targets.example.json) to `~/.config/paperboat-dev/targets.json`,
restrict access to the file to your user, and fill in your test machine names and SSH logins.
Set `PB_DEV_TARGETS_FILE` to use a different private file. Shell environment values take
precedence over the corresponding entries in the `smoke` object.

- Set `results_dir` to an absolute path to share local receipts across worktrees. Smoke
  and the regression gate use that directory. The default is the checkout's ignored
  `tools/device-smoke/results/` directory.
- `remote_hosts` maps roles to SSH destinations for remote tests and skew preflight.
  `skew_host` optionally selects the Linux host of the skew check; `SKEW_HOST` or its second
  argument overrides it, and without any of them the check refuses to run.
- Keep test-account IDs in `cleanup_accounts`. Use the configured test account for
  throwaway machines and keep account credentials out of the checkout.


## Fixtures (permanent, verified before every run)

A check that needs a fixture never SKIPs for a missing one: `smoke.sh` and `windows_checks.py` run
`preflight_fixtures.py` first, which reports every missing or broken fixture (what, and the command that fixes it) in one
list and exits 2 before any check starts. `preflight_fixtures.py --list` shows which check needs which fixture.
The settings live in the `smoke` object of `~/.config/paperboat-dev/targets.json` (keys must start with `SMOKE_`):

| Setting | Fixture | Used by |
|---|---|---|
| `SMOKE_CONSOLE_ORIGIN`, `SMOKE_PW_CHROMIUM`, `SMOKE_PW_MODULE` | the live console, headless Chromium and `playwright-core` (`npm i playwright-core` in `~/.config/paperboat-dev/pw`) that sign accounts in and mint enrollment tokens | every fixture below |
| `SMOKE_OPERATOR_STATE` | console session (Playwright storage state, mode 600) of the smoke team's owner `$SMOKE_OPERATOR_EMAIL`: `node console_session.mjs password $SMOKE_OPERATOR_EMAIL ~/.config/paperboat/console-workos.password STATE` | `config-team-default`, `team-business` |
| `SMOKE_FREE_STATE` | the **Free fixture account** (never subscribes; created once with `fresh_account.mjs signup ~/.config/paperboat-dev/free-account`, which leaves `account.json` and `state.json` there) | `free-plan` |
| `SMOKE_MAIL_URL`, `SMOKE_MAIL_CRED` | our own Mailpit, where throwaway accounts get their sign-up codes, and a mode-600 file with its `user=` and `password=` lines; without them mail.tm is used, which may offer no domain | every check that makes an account with `fresh_account.mjs` |
| `SMOKE_CONFIG_REPO` | `pujan-modha/paperboat-smoke-team-config`: a private GitHub repository connected to the operator account as a config repository (the account's GitHub connection already exists; connect another with `POST /v1/config-repositories` {provider github, numeric external_ref, display_name owner/name}); keep it, `config-team-default` only sets and unsets the team default | `config-team-default` |
| `database_host` (targets.json, not in `smoke`) | operator `psql` over ssh: `workspace_usage.py` caps or seeds the current usage period of one throwaway account (`final-<hex>@`, under six hours old; anything else is refused by the SQL) | `billing-console`, `bandwidth-throttle-send` |
| `SMOKE_FIXTURE_HOST`, `SMOKE_FIXTURE_PB` | an SSH host with passwordless Docker (a disposable Linux test host) and the Linux build for its architecture; `fixture_machine.sh` builds the container image there once | the four checks run by `fixture_checks.py` |
| `SMOKE_OPERATOR_API`, `~/.config/paperboat-dev/operator-cred` (the API origin; mode 600: operator email, password, authenticator key; `forward_live.py` format) | the smoke team `paperboat-smoke-paid` keeps a running paid plan and the SSO and SCIM add-ons. They are comp grants that end (the plan after at most 366 days): when preflight says the plan is gone, run `python3 operator_fixture.py ensure` (idempotent; never touches a Stripe subscription) | `config-team-default`, `team-business` |
| the same operator credential | the personal workspace of the account the smoke machines are paired to has its public links open to anyone, once: `python3 operator_fixture.py public-links --account <account.id of pb auth status --json>`. It stays on the Free plan; without this a plain request to its links gets 401 | every check that fetches a preview or tunnel by its public address |
| `~/.f19-s3ak`, `~/.f19-s3sk` (mode 600) | the S3 keys of the audit-log stream store | `team-business` |
| rsync on every Windows target (and `--peer` = the peer machine's **alias**: `pb scp`/`pb rsync` refuse a `machine_<id>` operand, a product bug recorded in the 2026-11-22 triage) | MSYS2 `rsync` on the machine `PATH` (`C:\msys64\usr\bin\pacman -S --noconfirm rsync`; `C:\msys64\usr\bin` on PATH) | `ssh-rsync` |

`fixture_checks.py free-plan|config-team-default|team-business|recording-key-rotation` (called by `smoke.sh`) gives each check its own throwaway
machines in containers on `SMOKE_FIXTURE_HOST` (`fixture_machine.sh up HOST NAME BUILD STATE`: paired as the account of the
stored console session, revoked by exact id when the check ends, on every exit path). `team-business` also starts, per run,
an S3 store (versitygw from its official image, filesystem backend, in the machine's own network namespace) because the check
reads the stored objects back as plain `.ndjson.gz` files, which MinIO's object format does not allow; nothing of it outlives the
run and no other host is involved (the server reaches it through the machine's ephemeral tunnel).
`recording-key-rotation` (PB-R1) needs a team that has no recording key (the team's first recording, started from the console, makes
generation 1), so every run makes its own, through the product: two throwaway console accounts (owner and member, `fresh_account.mjs`), a team
the owner creates with `pb team create` and pays in Stripe's **sandbox** Checkout with the 4242 test card (`stripe_checkout.mjs`; prod runs on
the Stripe sandbox until launch), the member invited and accepting, two machines of the owner (one runs `recordings_key_rotation.py`, the other is
the team machine that records) and the member's pb as a profile in the first machine's container. The recording starts only in the console, whose browser (node, Chromium,
the owner's session) is on the controller: the container asks for it through files and the controller runs `console_record_start.mjs`
(`console_start_bridge.py`). The member leaves the team, machines are revoked, and deleting the owner's account deletes the team and cancels its subscription; both accounts are gone when the run ends; a record that cannot be removed is reported as
`LEFT BEHIND` and fails the check.
`billing-console`, `bandwidth-throttle-send`, `plus-alias-signup` and `billing-team-lifecycle` (`billing_checks.py`) each make their own throwaway accounts and delete them
(which cancels the subscription). Money safety: nothing is typed into a Stripe page unless it is a test-mode one (a `cs_test_` Checkout or a `test_`
portal session AND the "Sandbox" badge, `stripe_pay.mjs`), and only the 4242 test card is used.

| Check | CHECKLIST cells | What it does |
|---|---|---|
| `billing-console` | F13-04C, F13-06, F13-04B | live console: Free plan screen and allowance card, Checkout to Pro monthly, paid card, portal switch to yearly and back with seeded spend (bandwidth window, billing day, allowance and spent bytes unchanged) |
| `bandwidth-throttle-send` | F13-03S, F13-06 | two containers, UDP blocked (relay only), fair-use amount used up: `pb send` finishes intact at 512 kbit/s and says why (the plan-limit cut was removed, 02e55fb13); the console card says "Slowed" |
| `billing-team-lifecycle` | F13-04 (part), F13-04C (Team monthly) | team bought on console Checkout; a seat added mid-cycle (charged at once: one more paid invoice) and removed, billing date unchanged; cancel and keep in the portal. Not covered: failed payment, grace, suspension, recovery (Stripe test clock and test API key needed) |
| (L37, L38 steps) | F13-04, F13-04C | `billing-console`: a Checkout left unpaid does not block the next one and can no longer be paid. `billing-team-lifecycle`: the removal survives cancel and keep, and the Seats section reads "3 seats until <date>, then 2." (" if you keep the plan" while cancelling), right after the removal and after a reload |
| `plus-alias-signup` | F13-07 | sign-ups with plus addresses of an existing account are refused by name; a plus address with no base account signs up; the base address signing up afterwards must not land in that account |
| `billing-renewal-failure` | F13-04, F13-04G | a declined renewal: past due, paid features for seven days (a retry adds nothing), only Free once the stored deadline has passed (moved by `workspace_usage.py lapse`), console messages, recovery by a good card |
| `billing-team-yearly` | F13-04 (Team seats yearly) | a two-seat team bought on Checkout, switched to yearly and back in the portal: seats, allowance and renewal time of day unchanged |
| `billing-usage-categories` | F13-02 | `usage_categories.py` on one container with UDP blocked drives every pb traffic kind to a second one; each is recorded and billing grows by the charged paths only; a download through a public tunnel appears as edge bytes |
| `billing-sandbox-purchase` | F13-05 (test mode) | verified catalog; unsigned, forged and stale webhooks refused; one $8 test-card purchase, one paid $8.00 invoice in the portal, the charge refunded; cancel keeps the plan to the paid date |
| `billing-declined-card` | F13-04 (failed payment at purchase), F13-05 (sandbox purchase) | a declined test card leaves the workspace Free and says why; the good card on the same Checkout recovers |
| `billing-topup` | F13-04T, F13-03T, F13-06A | Free refused (409), quantity limits, 200 GB bought on the console and credited once; with the plan allowance used up, relayed traffic is taken from the top-up |

### Access policy, API tokens, tunnel and preview rules (`access_checks.py`)

Each check makes its own throwaway account(s) and containers on `SMOKE_FIXTURE_HOST`: `policy-cli` (F18-01, F18-10, C244-C253, C289, C290),
`policy-capabilities` (F18-02: each machine capability follows its own action), `policy-token` (F18-06), `machine-tags` (F18-11, C262), `policy-team` (F18-02, F18-04, F18-05, F18-07, F18-08; a team paid in Stripe's
sandbox), `tunnel-create` (C279), `tunnel-route-rules` (F8-16), `tunnel-ip-rules` (F8-13, C280), `preview-ip-rules` (F7-09, C281),
`tunnel-origin` (F8-09..F8-12), `tunnel-origin-proxies` (F8-09). The two IP rule checks need `SMOKE_OBSERVER_SSH`, a second host with curl
and python3 whose public address differs from the controller's.

`billing-renewal-failure` and `billing-sandbox-purchase` need two things the console cannot do (end a trial so a renewal is billed, refund a
charge). `stripe_sandbox.py` does them **on the host that already holds the rehearsal's Stripe sandbox key** (`SMOKE_STRIPE_SANDBOX_HOST`,
`SMOKE_STRIPE_SANDBOX_KEY_FILE`). The key is read there and never copied or printed; anything but a test-mode key is refused, and only the
customer of a throwaway account younger than six hours is touched.

A controller that must not run a browser sets `SMOKE_PW_CHROMIUM` to `remote_chrome.sh` and `SMOKE_BROWSER_HOST` to a host with Chrome:
the browser runs there, node and every session state stay on the controller. Stripe Checkout offers a buyer in the US a list of payment
methods; `stripe_pay.mjs` picks "Card" there.

When a console session has expired, preflight says which one: sign it in again with `console_session.mjs` (operator) or
with the credentials in `free-account/account.json` (Free account).


## Browser rows

Real Chromium and WebKit, which meet the Free plan sign-in gate that curl and scripts never do (CHECKLIST F9-10,
`browser_links.py`). One run serves all five rows: a throwaway Free account and a throwaway machine with the build under
test (`SMOKE_FIXTURE_HOST`) make a public tunnel and a fresh preview; the browsers run on that host in the Playwright
image of the controller's `playwright-core` version (`PW_REAL_MODULE` or `SMOKE_PW_REAL_MODULE`; never on the
controller). `SMOKE_EDGE_ADDRESSES` (every managed edge IPv4 address, space separated) is required: each link is
opened through each address. It runs the browser canary's own code (`tools/probe/browser_canary.py --no-record`).

| Row | Passes when, through every edge in both engines |
| --- | --- |
| `browser-tunnel-signed-out`, `browser-preview-signed-out` | the visit ends on the sign-in page, with no Paperboat error page and no 5xx |
| `browser-tunnel-owner`, `browser-preview-owner` | the signed-in owner ends on the app (the run's marker), HTTP 200 |
| `browser-console-status` | the console calls no link "Live" while its visitors get a 5xx |

## Sign-in preflight

Before the first check, `windows_checks.py` and `smoke.sh` ask the server through every CLI profile the selected rows use
(`pb team list`, `profile_preflight.py`; `auth status` also says signed in for an expired session): the device's own
sign-in and, for the team checks, its second profile, plus the Unix fixtures named by `--owner-cmd`/`--member-cmd`. A row
whose profile is signed out is a FAIL row naming the profile and the command that signs it in, and its check does not run;
the other rows run. `smoke.sh` also writes a `sign-in:<device>` FAIL row for a target whose own sign-in is out. The
preflight never signs in, mints or copies a token.

## Console rows (browser)

`fixture_checks.py console-team-admin|console-signout-switch|console-invite-mail|console-recording-replay` (called by `smoke.sh`,
`console_rows.py`) drive the live console in headless Chromium on the controller. Only the replay row needs machines (`SMOKE_FIXTURE_HOST`). Run one browser at a time on the controller: the full
E2E gives every shard with these rows the `browser` lock. Every row keeps its step list in `results/fixture-checks/`, addresses removed.

| Row | Cell | What it does and what it leaves |
|---|---|---|
| `console-team-admin` | F19-13 | `check-f19.js` (roles, audit log filters, CSV export), `check-f19-security.js` and `check-audit-streams.js` on the smoke team with `SMOKE_OPERATOR_STATE`. Each export adds one `audit_log.exported` audit event (the log is append-only). A configured SSO connection, directory groups and the bypass log need an identity provider (`check-f19-sso-round.js`, by hand). |
| `console-signout-switch` | F2-07 | signs the owner in anew for this run (`SMOKE_OPERATOR_PASSWORD_FILE`, default `~/.config/paperboat-dev/console-workos.password`, mode 600), runs `check-machines-paging.js`, pages the real machine table when the account has over 50 machines (`check-machines-paging-stub.js` stays by hand: its in-tab fake races the real server render and fails at random), switches Personal ↔ team and signs that session out. It refuses to sign out `SMOKE_OPERATOR_STATE` and proves it still works. |
| `console-invite-mail` | F12-02-mail-live | invites a new disposable mail.tm inbox (only this run can read it; no other address is ever invited) to the smoke team, reads the mail, Resends from the console, opens the link signed out and signs up. `SMOKE_MAIL_CONSOLE_ORIGIN` is the console the server writes into mail links (default `SMOKE_CONSOLE_ORIGIN`); a link to another host fails and is not opened. The invitation is cancelled by its id and the account deleted. |
| `console-recording-replay` | F25-05 | a throwaway owner and sandbox-paid team as in `recording-key-rotation`; `record_for_replay.py` makes a ticking, a tiny and a ~40 MB recording on the team machine and `check-recordings.mjs` replays them in the browser (decrypt, play, pause, seek, speed, unknown recording, REC in the web terminal, then every replay rule removed while the long one downloads). A skipped step fails the row (except the offline-machine state, not in the cell). Deleting the account deletes the team. Linux recordings only; Windows and macOS targets stay with X-33. |

## Console page rows (console_pages.py)

`fixture_checks.py console-*` and `admin-panel` (also `smoke.sh` check ids) cover the signed-in console pages that the
four rows above do not; `console_pages.py` lists each row with its CHECKLIST ids. Every row signs up its own throwaway
account(s), pairs its own container machine(s) on `SMOKE_FIXTURE_HOST` (a Linux test host with the `test-systemd` image,
`test-systemd.Dockerfile`; `SMOKE_FIXTURE_PB` is the build under test) and removes both again, on failure too. Only
`console-public` (read only) and `console-terminal-fleet` use the smoke team owner's session.

The browser need not run on the controller. `console_browser.sh` starts a temporary CircleCI machine (circlepool.sh, one
per checkout; it ends with `down`, or by itself after 60 minutes), runs a Playwright server in a container on it, forwards
it over SSH and prints the settings the rows read; scripts and session files stay on the controller. A start takes about a
minute, longer while CircleCI queues the job behind other runs.

    eval "$(tools/device-smoke/console_browser.sh up)"     # also sets BROWSER_MACHINE
    python3 tools/device-smoke/fixture_checks.py console-tunnels
    tools/device-smoke/console_browser.sh down             # as soon as the job ends

`run 'CMD'` runs CMD in `console/` on the machine instead, on a copy of this checkout (tracked and unignored files, so no
`.env`), with bun, the repo's Go and the same browser: stub checks and pictures of unmerged pages, with nothing built on the
controller. Its background processes end with it; fetch pictures with `rsync "$BROWSER_MACHINE":pb/console/<dir>/ <dir>/`.

`console-terminal-fleet` needs `SMOKE_CONSOLE_TERMINAL_TARGETS="name,name:powershell"` (online macOS and Windows machines
of the smoke team owner). `console-announcements` and `admin-panel` use the operator credential file
(`~/.config/paperboat-dev/operator-cred`, `SMOKE_OPERATOR_CRED`); the admin panel origin is `SMOKE_ADMIN_ORIGIN`.
Full redacted logs are in `results/fixture-checks/`.

## Recipe rows (PLAN F26)

`recipe_checks.py` (smoke.sh `recipe-lifecycle`, `recipe-errors`, `recipe-vaults`, `recipe-api-tokens`, `recipe-lifetimes`,
`recipe-install:{container,linux,macos,windows}`; CHECKLIST F26-01..04, F26-06..08, X-47). One run makes one throwaway console
account (so the smoke account's ENV password never leaves the controller, and deleting the account takes every recipe, vault,
tag and machine with it) and a paired creator container on `SMOKE_FIXTURE_HOST` (`SMOKE_FIXTURE_PB`). Linux targets are
containers there. The real-machine rows are NOT RUN unless the run names a throwaway machine **with no Paperboat on it**:
`SMOKE_RECIPE_LINUX_SSH`, `SMOKE_RECIPE_MACOS_SSH` (passwordless sudo), `SMOKE_RECIPE_WINDOWS_SSH` (key login as an
administrator, e.g. a Windows test machine). A machine that has Paperboat, a paired smoke machine or a personal PC is refused untouched;
a used one is uninstalled at the end. The one-liner is the line `pb recipe create` prints (`curl -fsSL <installer> | sh`,
`irm <installer> | iex`), with `PB_RECIPE` on stdin, pinned to `--expect-version` when that is a release. `recipe-lifetimes`
takes about 10 minutes. Not automated: the console's offer to create a missing vault (its recipe editor was removed on
2026-11-21; the CLI path is checked) and reading the server's stored vault bytes.

`recipe-apply:{container,windows}` (F26-05) pairs a machine from one commented recipe file with every section and restarts its daemon; the
config repository is a public HTTPS one (`SMOKE_RECIPE_CONFIG_URL`). A Windows target needs `python`. The script also takes
`linux` and `macos`; a variant becomes a smoke row after its first passing run on a real machine.

## Rows that need an account of their own (F10-07, F27-05, F1-03)

`account_rows.py` runs on the same harness and settings with its own throwaway account. smoke.sh rows:
`env-vault-reset-locked:{container,macos,windows}` (reset of a locked ENV vault), `held-web-ports:{container,macos,windows}` (a web
server holds 80/443 before Paperboat starts; Linux (nft) and macOS (PF) keep working behind the guard's redirect with `pb doctor`
healthy; on Windows IIS takes :80, doctor names it and recovers when IIS stops: the machine needs the IIS service installed and
stopped, and a disabled one is enabled only for the check) and `pair-token-refusals:{linux,macos,windows}` (the other OS's pasted
command, and a used, revoked and expired token; about 13 minutes because the expired token is waited out). The rows without
`:container` use the clean `SMOKE_RECIPE_<OS>_SSH` machine and are NOT RUN without it. The wrong-platform paste needs `pwsh` on
Linux and macOS and Git bash on Windows. Not automated: a pairing the server refuses as an unsupported platform (no supported test
OS can send one).


## Device path rows (`device_paths.py`)

`device_paths.py` drives a target machine and a Linux peer paired to the same account (peer containers by
`tools/probe/canary-setup.sh` on `--host`, or a Linux peer machine itself with `--peer-ssh`): `rebind` (F21-49,
the target's network cut while its UDP source ports move, then inbound exec within the limit), `relay`
(F21-51, cold first contact with the relays dropped and with the direct path dropped), `direct` (F21-160,
Linux target only: a dead direct path mid-stream resumes over the relay within the limit, and a 20 MB
output arrives intact over a link limited to `--mtu`, default 1350) and `udp443` (PR-02). Targets: `--mac`
HOST, `--windows` (`PB_SMOKE_WINDOWS_PB`, `SMOKE_WINDOWS_SSH`) or `--linux` CONTAINER on `--host` (the Linux
legs of the deleted `direct_path.py`, `rebind.py` and `relay_paths.py`; cut, masquerade and MTU rules are
host iptables between the two container addresses, each with a dead-man timer, removed on every exit path).

Smoke rows `device-paths-rebind:linux`, `device-paths-relay:linux` and `device-paths-direct:linux` run the
Linux legs from `smoke.sh` when the fixture is set (`SMOKE_DEVICE_PATHS_HOST`, `SMOKE_DEVICE_PATHS_TARGET`,
`SMOKE_DEVICE_PATHS_PEER`, plus `SMOKE_DEVICE_PATHS_RELAY` comma-separated for the relay leg and optional
`SMOKE_DEVICE_PATHS_MTU`); otherwise each row is NOT RUN naming the missing setting. Selftest:
`test_device_paths.py` (rule shapes, moved-port counting, stream stall math, target selection).

## Go tests on a Windows test machine

```sh
tools/win-remote-test.sh <windows-host> cli                 # whole module; also: shared, ./internal/x/..., RUN=TestName, RACE=-race
```

Never run `go test` in a plain SSH session: it is a network logon in session 0 (no console, some pipes and child
processes refused, git cannot create folders), so a raw `go test ./...` of the cli failed 273 tests that pass for a user
(2026-11-22). `win-remote-test.sh` syncs the committed HEAD, then runs `tools/win-test.sh` as a scheduled task of the
machine's own user (`/IT /RL HIGHEST`), which starts in the logged-on console session, the session GitHub's runner steps
use. `win-test.sh` is also what test.yml's platform job runs, so a Windows test machine result and a CI result mean the same thing:
every test binary runs through `cli/tools/win-test-exec` with an unelevated token and a private TEMP/APPDATA the token
owns; the tests in `cli/tools/win-test-exec/elevated_tests.txt` run second, elevated, and the run fails if one of them
never ran (a renamed or deleted test). Every failure is collected, none stops the run. The run prints counts and every
skipped test; the `go test -json` events and the log are copied to `$WIN_TEST_OUT` (default `/tmp/pb-win-test-<host>-<sha>`);
the CI job uploads the same events as the artifact `gotest-events-<module>-windows`. The first run on a machine downloads
the Go toolchain and modules (about 3 minutes extra); a full cli run takes about 10 minutes. One job per host at a time.

Send these to windows-test, they cannot run on a runner:

- anything that reboots, sleeps or logs the user off (the runner and its tunnel do not come back);
- anything that needs a signed-in desktop: tray or toast UI, a browser opened by `pb login`;
- Windows Sandbox, Hyper-V guests, and rows that are about Windows 11 itself (the runner is Windows Server);
- LAN rows: direct peer-to-peer on one network, mDNS/local names, cutting the network (it cuts the tunnel);
- non-administrator installs and UAC prompts (the SSH session is already elevated, there is no second user);
- anything longer than 5 hours.

## SSO from the Windows CLI (F19-03, F19-04)

`sso_windows.py` runs `pb login` (SSO sign-in, exit code read from the process) and the Require-SSO flow (a real non-SSO
member's Windows `pb team get` refused with `team_sso_required`, works when exempt and after Require SSO is off) on one
runner. Each result line has the device, the command and the exit code. Console sessions come from `console_session.mjs`
(`password EMAIL PASSWORD_FILE OUT` for a password account, `sso USER FIXTURE OUT` with `IDP_START` for an IdP user).

```sh
export SMOKE_WINDOWS_SSH=<windows-host> PB_SMOKE_WINDOWS_PB='C:\Program Files\Paperboat\bin\pb.exe'   # pb install ran, no pair
python3 tools/device-smoke/sso_windows.py login --team T --sso-state alice.json --out f19-03.out
python3 tools/device-smoke/sso_windows.py require-sso --team T --member-state m.json --owner-state o.json --out f19-04.out
```
Each run enrolls the runner as a machine of the signed-in account: revoke that record by exact id afterwards.
