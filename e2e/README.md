# Paperboat golden-path E2E

The soft-launch gate tests, G-01..G-37, G-39, G-40, G-42, G-44..G-48, G-51, G-52, G-54, G-57..G-61 and G-62..G-64, and nothing else.
The spec is the golden table (id, steps, pass
condition); one module under `suites/golden/` holds one row. The older scripts in `tools/device-smoke` are
untouched and are not part of this suite.

## G-33: what a person gets at a terminal (macos, windows)

    python3 -m e2e run --tests G-33 --platforms macos --copies 1                      # the published one-liner
    E2E_G33_INSTALL=build E2E_BUILD_SHA=<main sha> \
      python3 -m e2e run --tests G-33 --platforms macos --copies 1                    # that build, its install.sh
    # published URL: E2E_INSTALL_URL (default: install_url in e2e/published.json). Both modes work on macos and windows.

Not reproduced: the Mac user is new and has no desktop session or Terminal.app; over ssh Windows shows no UAC.

## Grouped mode: one cell shares one fixture (`e2e run --grouped`, `e2e plan`)

Today's `e2e run` is one cell per row, platform and copy: each signs up its own account, installs and pairs its own
machines and buys its own team. `--grouped` runs, per platform and copy, **one cell** for every row that can share:

    python3 -m e2e plan --copies 3                 # cells -> rows -> hosts, counts per pool, estimated time, against today
    python3 -m e2e run --grouped --platforms linux --copies 3 --jobs 8      # the old mode is unchanged without the flag

`e2e/core/plan.py` is the one table that says what every row is (the lead adds a new row there; a selftest fails for a row
in `meta.IDS` that is missing): **SHARED** (does not harm the account, machines, team or browser: runs on what the rows
before it left), **LAST** (destructive to the fixture: runs after every SHARED row in its `order`, the one that ends the
fixture last) or **OWN** (a fresh machine, a stock image, a network cut, a pristine account: a cell of its own, as today).
Container platforms are always cells of their own.

A group cell (`core/group.py`) signs one throwaway account up, claims the union of its rows' hosts once before any row's
first step (browser runner and Linux hosts first, a Mac or Windows host last), pairs a machine when the first row asks for
the `n`-th machine of a platform under an account (every later row gets the same one), buys the team when the first row
asks (`t.team()`, needs `team`; `teams.create_with_member` shares it too), and shares one browser runner per account. A
row is the unchanged module: it gets a `RowT` (T's methods, its own steps, notes, cleanups, transcript and verdict) and
its own `<run dir>/<id>/<platform>/<copy>/result.json`. What belongs to no row (the fixture's setup, the uninstall and
leftovers checks of every host, the account's deletion) is the record `CELL` under `<run dir>/GROUP/<platform>/<copy>/`.

After every row the cell checks the fixture: a machine a row stopped or took offline is started again, the account's
session must answer. When it cannot be repaired, the rows after it are **SETUP-FAIL** and name the row and the cause; the
row that did it keeps its own verdict. A SHARED row that claims a fresh machine (`t.device`) is SETUP-FAIL and says it is OWN.

## Run

From the controller (the host that owns the runner board and the pool SSH aliases), at current `origin/main`:

    python3 -m e2e list                       # the tests, platforms, timeouts, proofs
    python3 -m e2e run --tests G-12 --platforms linux --copies 3 --jobs 8
    python3 -m e2e run --tests G-12 --platforms linux --copies 1 --break G-12:daemon-stopped   # must FAIL
    python3 -m e2e report ~/e2e-runs/<run id>
    python3 -m e2e rerun <run id>             # the cells that did not pass, again, as attempt 2, 3, ... of the same run
    python3 -m unittest discover -s e2e/selftests -t .      # harness self-tests, no devices

Standard library only; no pip install. The controller only orchestrates over SSH: builds, browsers and pb all
run on claimed pool runners. Run directory: `$E2E_RUNS` (default `~/e2e-runs`)`/<run id>/<test>/<platform>/<copy>/`
with `result.json`, `transcript.log`, `process.log` and, when the cell did not pass, `evidence/`. Until the cell's
cleanup is over, `result.json` says `"verdict": "PROVISIONAL"` (`provisional_verdict`: what it is so far); cleanup can
still fail a cell. `failed_steps`, and `report.md` line by line, list every failure, cleanup's included.

**pb's logs are saved before anything removes them**, in every cell whatever the verdict:
`evidence/before-removal/<nn>-<machine>/` (`fixtures/removal_logs.py`; what is read: `platforms/pblogs.py`). The drivers
do it immediately before every `uninstall` and `purge` and before a container is removed (diagnostic events, renewal
lines and renewal records are read last; each directory's newest file comes before any older one): the cleanup check, a row's own uninstall,
a finished lane's leftovers; G-33 does it before the person's own uninstall. A second removal saves again only if
something of pb is still there. Linux: `paperboatd.service`'s journal since the cell started (the one unit; its host and sessions
children log into it) and other accounts'; containers: `docker logs` and the daemon log; macOS and Windows: the service log files. All:
`logs`, `diagnostics`, `renewal-lines` and `renewal-state`. A renewal attempt the build records is a diagnostic event
from `renewal.go` with `reason`, `after_backoff` and `first_in_process` (a local failure: `error_class`,
`caller_canceled`; none of it reaches a service log), and a failed renewal request one with operation
`identity_renewal`, its cause and, when known, `http_status`. The selftests show only that such records pass the reads
and redaction, not that a build writes them; of `renewal-backoff.json` only `failures` and `retry_at` are read. Redacted before
it is written; 2 MB per file, 240 s per save. `CUT SHORT` says what was left out and
`NOT COLLECTED` what could not be read, in the file and in the result's notes; neither stops the uninstall or changes
the verdict. When the removals are over, with the machine still held, it is read once more (`...-after-removal/`): a
unit journal, the Windows event log and `docker logs` (read before `docker rm`) outlive pb and hold the lines written
while it was uninstalled; a log file that went with pb says it is not there.

**G-32 and G-33** (`server_logs_always`) also keep, in every cell whatever its verdict, the server, edge and relay logs
from the cell's start to after its last cleanup, every uninstall and the account's removal among them:
`evidence/through-uninstall/` (`server.log.gz`, `edge-<node>.log.gz`, `relay-<node>.log.gz` for `eu-1`, `us-west-1` and
`anvit`; a failed cell's `evidence/` holds the same files for the seconds to its failure). Each file holds every line
stamped inside the cell's window ([cell start − 15 s, capture + 15 s], both ends inclusive, the window `window.txt`
records), redacted and gzipped, with no size cap and no filtering beyond the window: `window.txt` says the window,
the bytes kept per file and what is `NOT COLLECTED`. (Plain kept copies from older runs still read as text; the
harness writes only `.gz`.)

**Triage.** Logs are collected after every run; `python3 -m e2e triage <run id|dir> [--out DIR]` reads them
systematically, and `run`/`rerun` run it automatically at the end (a triage failure never changes a verdict or the
exit code). For every non-PASS cell (each `attempt-N` included) it extracts the decisive error lines from that
cell's own evidence only: the failing step's reason and the `CheckFailed`/`SetupError`/`CellTimeout`/traceback
last lines of `transcript.log`/`process.log` (with the last lines before a timeout), the `*diagnostics*` logs,
`pb doctor` output and the service/journal logs saved by the harness — `evidence/*diagnostics*.log`, `pb doctor`,
the logs in `evidence/before-removal/<nn>-<machine>/` (the newest saves; within them the named daemon files
`last-unexpected-failure.txt` and `paperboatd.log`, the host child's logs and `start-failure.txt`, which
`platforms/pblogs.py` pulls on every platform and keeps before any removal, rollback included) — the
server/edge/relay lines of the cell's own window naming its support refs (`support_<uuid>` in its
transcript/evidence) and machine names (`evidence/server.log` or `server.log.gz`, `edge-<node>.log`,
`relay-<node>.log`, and the same under `evidence/through-uninstall/`), and the tracker events the harness
collected (`evidence/tracker-events.json`: searched for the support refs; with no such file the output records
the refs and a ready-to-run read-only `pb-glitchtip-ro` lookup command and says `tracker: not queried` — triage
itself calls no external service). Each cell's decisive first error is normalised (ids, support refs, hex ids,
machine names, timestamps, durations, ports, temp/run paths, versions and counts stripped; a JSON error
contributes its code and message, a following `pb: cause:` line joins it), hashed, and cells are grouped by
signature: same signature across rows/platforms is one root cause. `<run dir>/triage.md` (a short table first:
signature, cells count, class guess; then per-signature detail with the first raw error line as `file:line`,
the evidence paths, support refs and tracker status) and `triage.json` are written redacted (`core/redact.py`),
signatures ordered by number of cells. Class guesses, with the rule that gave each: **infra** — `CellTimeout`
while claiming, `queued for`, `only 0 of N machines are free`, ssh connection refused, `does not answer over
ssh`, a runner that starts unanswered (or stops answering during a claim); **harness** — `SetupError`, a Python
traceback in `e2e/` frames, selftest-style errors, `stale expected wording`; **product** — pb exit non-zero
with a `support_` reference, `unknown service operation`, daemon-start failures, Offline-bound failures;
anything else is `unclassified`.

## Verdicts

Every cell ends as exactly one of:

- **PASS** every assertion held.
- **FAIL** the product did not do what the row says. An unexplained exception in the test phase is FAIL.
- **SETUP-FAIL** the cell never got a fair chance: anything raised inside `t.setup(...)` (claiming runners,
  install-as-fixture, sign-up) or an explicit `SetupError`. A FAIL caused by something other than a failed
  assertion (no recorded step failure, and the body did not end in a `CheckFailed`: an ssh error, a crash) is SETUP-FAIL
  when one of its claimed runners is provably gone: it does not answer over ssh, and the runner board shows it down or DEAD
  or its lease is past (`runner_gone` in result.json; the original failure stays in the reason). A failed assertion,
  recorded or not, stays FAIL; the runner loss is only noted in `runner_gone` (`context.blame_lost_runner`, the one owner,
  used by cells and rows). A `t.wait_until` that times out is a failed assertion too.

**Reruns never replace a result.** `e2e rerun <run id|dir>` runs every cell of that run that did not pass (a group cell's rows
as plain cells; sabotage runs are refused) against the build the run tested, under the same run id and the same copy numbers.
Attempt 1 is the cell's directory; attempt N is `<test>/<platform>/<copy>/attempt-N/`, with its own `transcript.log`,
`process.log`, `result.json` and `evidence/`. `process.log` and `transcript.log` are only appended to, and a second `run` into
a directory that holds a run is refused. `attempts.json` lists every attempt; `results.json` has one record per cell, with
`attempts` when it ran more than once, and `report.md` lists every attempt of those cells. The cell's verdict
(`verdict.settled`): a FAIL in any attempt stays FAIL (the failing attempt's reason and evidence stand for the cell); only a
SETUP-FAIL is cleared by a later PASS. A group cell's own record (`CELL-...`, fixture and cleanup) is not run: once any of its rows
ran again it gets one more attempt, the worst of its rows' settled verdicts, so it is PASS when every row passes, FAIL when
any row fails, SETUP-FAIL while a row still is; a FAIL of the record itself stays. A cell that never started does not exist
in the record, so a rerun cannot clear it: start it with `e2e run`.

A runner is claimed only with enough lease left: `900 + min(timeout, 1.5 x p95) + 600` seconds, p95 being the measured
time PASS cells of the test held runners (`fixtures/durations.json`; without data the timeout takes its place).
Refresh it with `python3 -m e2e.tools.measure_durations <run root>`.

**An unverified console is no pass.** A cell that gets a browser (to sign up, to approve a sign-in, or to test the
console) is SETUP-FAIL when the served console is older than the build under test, unknown or unreadable. For a run that
is not final, `E2E_CONSOLE_SKEW=record` runs it anyway: `result.json` then has `console_unverified`, and `report.md` says
so at the top and beside the verdict.
To ask the gate without a cell: `python3 -m e2e.tools.console_check <build-sha>` prints the served console's commit
and `VERIFIED` or why not; it exits 0 only when verified.

**G-33 runs on a host no pb was ever installed on.** Its claim refuses a used Mac or Windows host, releases it and takes
another; with none left the cell is SETUP-FAIL and names each refused host and why. Every cell that claims a Mac or
Windows host first writes `/Users/Shared/pbe2e-host-used` or `C:\ProgramData\pbe2e-host-used`, which no uninstall or
cleanup removes; installs made outside the suite are known by what they leave (`fixtures/hostmark.py`). A host that
cannot be read is refused. Pool runners are single-use for this row: start fresh ones for it.

**What may stay on Windows (G-33's PATH check).** Microsoft's OpenSSH and its one Machine PATH entry
`C:\\Program Files\\OpenSSH\\`, only when Paperboat installed it in that cell (`fixtures/windows_openssh.py`: absent
before; the product's `openssh-install.json` of this cell, read before `pb uninstall`, or for a build not known to write
it, its `firewall-state.json`; the approved, signed package). `report.md` lists each allowance
under "Allowed to stay after pb uninstall"; without proof the entry is a leftover that says why.

**Uninstall is part of every row.** Cleanup first runs `pb uninstall` (the user's command, with its confirmation) on
every machine pb was fully installed on, as the test left it: nothing is restarted, stopped or purged before. Linux and
macOS: nothing may be left 30 s after it returns. Windows: the receipt's `completion_status_path` (its shape is checked
first) is polled until `completed`, `failed` or `timed_out` and the helper process is gone, 6 minutes at most; anything
left after `completed` counts, by the leftovers check or by the status file itself. `failed`, `timed_out`, no final state
in time and a missing or unreadable status are all FAIL. The cell is FAIL at `cleanup: pb uninstall leaves nothing
behind` (one more failed step if it already failed). The failure names every entry left; `evidence/uninstall-<device>.log`
and, on Windows, `uninstall-<device>-status.json` keep the rest. The purge follows, so the host ends clean.

The Paperboat Inbox is judged from `~/Paperboat` before and after (`fixtures/uninstall_inbox.py`; names and sizes in
`evidence/inbox-<device>.log`; G-26 and G-33 too). With no user file in the Inbox, it and `~/Paperboat` must be gone.
With any, each must be unchanged and uninstall must say it kept the Inbox (its sentence, or `inbox_kept`). Not user
files: empty folders, OS clutter (`.DS_Store`, `._*`, `.localized`, `Icon\r`, `desktop.ini`, `Thumbs.db`) and
Paperboat's own files in the Inbox folder, the journal's crash temporaries included (`MARKERS`, full names only). All else is one, other dot files and links included (a link is
not followed and must keep its target). Builds without this product rule fail here.

Not checked: SETUP-FAIL cells, sabotage runs, a row that removed pb itself. Where the check cannot be made (a machine
that does not answer or whose lease is over, ssh failing) nothing is held against pb and a cell that had passed is
SETUP-FAIL (`uninstall_not_checked_<device>`). A row that installs with its own commands calls `device.installed()` once
the install exits 0.

**The run starts its free runners; a cell only claims (`fixtures/poolwatch.py`).** No keeper and no warm pool: the
run's parent starts, in the background, what the cells still to finish hold at once (`plan.wave`, at most what each
pool can hold) with the pool's own `<pool>.sh start N HOURS` in `E2E_LINUX_POOL` (circlepool: CircleCI, 30 at once,
free; linuxpool on the GitHub accounts `linuxpool.sh plan` lists as ready), `macpool.sh` and `winpool.sh`. It never
waits on a CircleCI job queued behind lane CI (`CIRCLEPOOL_SSH_WAIT=0`; the board shows the host once it is up), and
counts a dispatched host as on its way for `circlepool.sh` QUEUE_WAIT (45 min). A host whose lease no longer covers a
new cell's take (the hold plus `TAKE_MARGIN_MINUTES`) is not counted, and once nobody holds it, it is ended so that its
CircleCI job slot goes to its replacement. Each host's real lease end, read from the host, goes into
`~/.ssh/<pool>-claims/N.end`, which `runner` and `pool.lease_left` read before the dispatch note. The run prints
`pools: <pool> held H, up U (K usable), coming C, need N [STARVING]` at its start and every 5 minutes. A runner stays up
for cell after cell; the run ends what it started and nobody holds when it is over (its ledger: `<run dir>/started`).
A run that is killed cannot end its runners: they end with their lease (1 h on circlepool; on GitHub what the
run still needed by its plan when the runner was started, plus 30 minutes, 1 to 5 h: `poolwatch.run_hours`).
`RUNNER_POOL_DIR` is where `linuxpool.sh`, `macpool.sh` and `winpool.sh` are (as for `~/bin/runner`); `E2E_POOL_SCRIPTS`
replaces every script (the selftests point it at nothing). Everything a Linux reservation does while it holds nothing
(the shared state lock, the board, the takes) is queue time (`E2E_QUEUE_WAIT`), never setup time.

**Blacksmith macOS and Windows VMs** (`fixtures/blacksmith.py`) are paid by the minute. A claim asks for one
(`runner take --blacksmith`) only after every free host of that OS was tried and none was usable, once per claim; the VM
passes the same lease, golden and clean checks as any host, and a rejected one is destroyed at once. A macOS or Windows
row therefore claims the machine of its platform **last** (selftests walk every such row): a cell that holds a Blacksmith
VM gets no further host, and that VM is freed first, like a Mac. It is destroyed on every way out (pass, fail, failed
prepare, deadline, SIGTERM; both signals wait while a VM is being taken or freed), and `runner free` exit 5, 7 or
anything unexpected is tried again for 5 minutes (3 times at least). Exit 3 or another cell's lock is left alone. If the
cell process dies, the run's process frees what the cell's `blacksmith.json` lists; the last backstop is the VM ending
after 20 minutes without an SSH session. `E2E_BLACKSMITH_MAX` (default **31**: the Blacksmith-only slots, winpool 15-30 and macpool 16-30; `0` = off) caps the VMs one run holds at a
time. `result.json` has `blacksmith`: per take the host, `minutes` and `state` (`freed`, `not started`, or
`unconfirmed`, which is also a loud `leftovers` entry and heads the report's Blacksmith section). Take, renew and free
use `E2E_BLACKSMITH_TOOL` (default `~/bin/runner`), never `E2E_RUNNER_TOOL`: a wrapper that tries a failed command
again could start a second paid VM. Selftests never reach the real tool.

There is no skip, retry or rerun. A group (test x platform) passes only when every copy passes (`3/3`).

On FAIL or SETUP-FAIL the harness takes, before cleanup: each device's service and daemon logs (journal /
launchd and `log show` / Windows Event Log / `docker logs`), `pb doctor`, the command transcript, support
references (search them in GlitchTip), server, edge and relay logs for the same seconds (read-only; every line in
the cell's window, redacted and gzipped as `evidence/*.log.gz`, uncapped), and for
browser steps screenshots and a HAR. Everything text is redacted.

## Layout

    core/       verdicts, test metadata, the `t` context, cell process, parallel runner, redaction, config
    platforms/  one Device driver per platform: linux (systemd), macos, windows, container (stock images)
    fixtures/   build under test, pool runners, throwaway accounts, browser, server logs
    suites/golden/  g01_..g33_.py, browser/*.mjs (page drivers), proofs.json
    tools/      operator helpers
    selftests/  the harness must never report a false PASS

Platforms: `linux` `macos` `windows` `debian` `ubuntu` `alpine` `web`. The three container platforms belong to
the Docker row (G-07) only; every other device row runs on the three hosts. `web` is a browser-only row: one cell
stands for every OS. Container image tags are pinned only in `core/platforms.py`. The container rows build no image:
their containers are the stock official ones, installed with the published one-liner, running
`pb daemon --foreground` (no systemd).

## Packed Linux machines (the default; `E2E_PACK=0` turns it off)

A runner-started cell's Linux machines are containers on a pool host shared with other cells (`fixtures/packed.py`,
`hostbudget.Place`), made for the cell and removed with it, each with its own address, hostname and ssh host keys. The
kind follows the cell's rows (`core/plan.py`): `plain` when every row has `box=...` (pb's container mode, no systemd, 1
unit); else `systemd` (privileged, driven over ssh as a Linux host, 2 units; `boxpool.sh box`); a `real=...` row keeps
whole hosts (G-47 reboot, G-32 region by egress address, G-48 sign-in burst from the shared address, G-45 net_blip's
systemd-unit cut). Docker, iptables, nft and the TLS rig run in a `systemd` box (its `/var/lib/docker` and
`/var/lib/containerd` are volumes; measured 2026-12-17), so G-37/39/46/51/59/60/61 are boxes. A group's `box`
rows run as a cell of their own (`<name>-box`), and so do its `real` rows (`<name>-real`): no row is placed heavier than
it needs because of a group-mate; `e2e plan` prints the cells per placement and each real host's reason. A host's units come from its memory (20 on 8 GB; `E2E_PACK_UNITS` overrides). The
browser runner stays a host (slots, below); macOS and Windows machines are hosts. On circlepool
(`E2E_LINUX_POOL=circlepool`, 60 minute hosts) a claim asks the cell's whole lease, never less: a group cell asks the
planner's own estimate of it (`group.group_lease`: its fixture, 1.5 x its rows' measured steps, its cleanup, 5 minutes),
so a planned cell fits a fresh host and never starts on one that ends under it. `e2e plan` runs the cells against
these leases (`plan.Hosts`, `plan.LEASES`): no host before its first one is up (circlepool: 20 min, the measured CircleCI
queue behind lane CI plus the tunnel; GitHub: 3 min), a host serves 57 min (circlepool) or up to 5 h (GitHub, sized to the run), takes no cell
below poolwatch's take lease (30 / 40 min) or one it would not outlive by 5 min, and is then ended and replaced.

## Linux hosts on Modal (`E2E_MODAL=1`)

With `E2E_MODAL=1` every machine a row asks for as P.LINUX is a Modal sandbox instead of a pool runner
(`fixtures/modal_host.py`, `modal_worker.py`); only the browser runner and rows `core/plan.py` marks `real=...` keep pool
hosts (G-47: a real reboot of a reboot host, an Azure VM; G-32: region placement by the server's view of the host's address, not yet proven on a Modal `region` sandbox). The sandbox is a
`runtime='vm'` one (real kernel: iptables, nft, tc, dockerd) with Ubuntu 24.04, systemd as PID 1 of its own PID namespace,
user `runner` (sudo -n), sshd, a fresh boot id per boot, and the packages the rows use (`LINUX_PACKAGES`). It is
a Linux host for the rows: ssh as `runner`, host key pinned at the start (G-13 rotates it on purpose). Measured on one
host 2026-12-03: systemd, journalctl, /proc/<pid>/ns/pid, writes under /etc /var/lib
/run, apt, tc, iptables, nft netdev egress + the `netblock` apply/present/remove scripts with their systemd timer, docker
(privileged, build, a systemd container), the server/install host/UDP, 127.100.x listeners, zsh/fish/bash-completion and
sshd host-key rotation all work. `region` (`us`, `eu`, ...) places a sandbox (egress country measured DE / US).

Start the whole run with Modal (copies 3) and read its cost with `python3 -m e2e plan --copies 3 --modal`. One row:

    E2E_MODAL=1 python3 -m e2e.tools.modal_proof --row G-13 --platform linux

Docker-container rows (G-07 and friends, `container.py`) use the same worker image flavour `container`.

## Build under test

`E2E_BUILD_SHA=<commit on origin/main>` pins a frozen commit instead of the tip (a release under test); every
platform builds from it and every result records it. `E2E_BUILD_REF=<branch of origin>` also lets the pin be a commit
of that one branch: a release candidate that main will fast-forward to. It does nothing without `E2E_BUILD_SHA`.

`E2E_BUILD_HOST=pbvm2,hermes` (only these two names; unset: none) builds on the first of these own hosts that
`runner take <name> 40` gives us and that has Go and 5 GB free in `$HOME`, so a build does not wait for a pool runner;
else a pool runner as usual. They run live pb installs, so they are build-only: the golden guard still refuses both for
every device, peer, browser and cleanup, and a build there touches only its own `~/e2e-build-<sha>[-sabotage]-<pid>`
and its own Go cache `~/.cache/e2e-go-build` (never the host's shared one).

One build per run for current `origin/main` (`fixtures/build.py`; the SHA is recorded in every result as `build_sha`).
By default (`E2E_BUILD_SOURCE` unset or `release`) it is the **published release** (Latest) of that commit, nothing is
compiled: `build.from_release` downloads the four binaries and `SHA256SUMS`/`SHA256SUMS.sig` from the installer's own
release URL (`<release_origin>/<E2E_RELEASE_REPO>/releases/download/<tag>/`, origin from `published.json` or
`E2E_RELEASE_ORIGIN`), checks the signature with the key in `cli/tools/install.sh` and every binary against the signed
sums, and caches it as `~/e2e-builds/<sha>/<tag>/` (manifest `source: release`). It is SETUP-FAIL, naming the files, when
a file under `cli/` or `shared/` differs between the release and the commit. `E2E_BUILD_SOURCE=compile` builds the
commit on a pool runner or such a build host with `tools/device-smoke/build_devices.py` instead. Every platform runs
that build. In containers the same binary is copied into the stock image and used as a user would right after
installing: `pb daemon --foreground` with the one-shot token.

The **published** curl install is one extra G-07 check per image, run when a release of current main is out:

    python3 -m e2e run --tests G-07 --platforms debian,ubuntu,alpine --container-install published

It runs the published one-liner unchanged and is SETUP-FAIL unless that release's `cli/` and `shared/` equal
`origin/main`'s. `E2E_ALLOW_STALE_RELEASE=1` only dry-runs it against an older release: the result is stamped
`stale_release` and never counts as validation (a failure in that dry run is still evidence about the
published installer).

## G-32: two regions (EU and US)

G-32 runs one Linux machine in each region and cuts one region's node off **on the test machines only** (relay
failover: on the EU machine, the node of whichever relay `pb status` then names as its home; nftables rules;
the node, its DNS and every other machine are untouched, so other cells can run beside it). The product does not say
which host or node is in which region, so the run is told:

    E2E_G32_EU_HOSTS=az-sec-1,az-sec-2   # golden Linux hosts in the EU (this is the default)
    E2E_G32_US_HOSTS=az-wu2-2            # golden Linux hosts in the US (default)
    E2E_G32_EU_NODE=<name or address>    # the EU region's node (edge and relay), comma separated; no default
    E2E_G32_US_NODE=<name or address>    # the US region's node; no default
    E2E_G32_US_REGION=us                 # its region id (default)
    E2E_G32_EU_REGION=                   # empty: the one other region `pb relay list` names

Those hosts are claimed before the cell's browser host, so no shared browser host lands on them; another run's browser
slot on one of them makes the cell wait. With one US host, copies run one after another.

A block (`fixtures/netblock.py`) is only set on a golden host, and only for addresses that neither the test machines
nor the controller need for the API, console, download, DNS, gateway or an ssh connection; a node that shares such an
address is not cut, the other one is, and the result says what was not covered. The controller records each block
before it is set (`$E2E_NETBLOCK_STATE`, default `~/.local/state/pbe2e-golden/netblocks`), the machine arms its own
removal (10 minutes), and the block is removed and verified gone by the body, by cleanup (also on SIGTERM) and by the
run process after a dead cell. While a record is left, the host is not handed back and no cell takes it until the
removal is verified; the message names the host and the removal command.

## Writing a test

```python
from e2e.core.meta import golden
from e2e.core import platforms as P

@golden('G-12', title='pb exec: output, exit code, stdin, offline error', platforms=P.HOSTS,
        asserts=['hi on stdout and exit 7', 'piped stdin arrives', 'offline target: bounded actionable error'],
        timeout=600, needs=['account', 'devices:2'],
        breaks={'daemon-stopped': 'the target daemon is stopped before the online exec'})
def run(t):
    account = t.account()
    source = t.machine(account, 'source')
    target = t.machine(account, 'target')
    if t.broken('daemon-stopped'):
        target.daemon_stop()
    with t.step('stdout and exit code'):
        result = source.pb('exec', target.name, '--', *target.shell('echo hi; exit 7'), timeout=90)
        t.equal(result.code, 7, 'exit code')
```

Rules:

- A sabotage switch breaks the **product condition** (stop the daemon, revoke the token, stop the origin),
  never the expected value. With it on, the cell must say FAIL at the intended step. Record each shown proof
  in `suites/golden/proofs.json`: `{"G-12": [{"break": "daemon-stopped", "platform": "linux",
  "verdict": "FAIL", "step": "...", "run": "<run id>", "sha": "<build sha>"}]}`.
- Assertions: `t.check`, `t.equal`. Waits: `t.wait_until(probe, timeout, what)` with a bound taken from the
  product's own contract. `t.pause(seconds, why)` only when the behaviour itself is a fixed time. No bare
  sleep, no retry loop that hides a failure.
- Everything the test needs that is not the behaviour under test goes in `with t.setup('...'):`.
- Anything created outside the fixtures is removed with `t.cleanup(action, what)`.
- Register every secret the moment you hold it: `t.secret(value)`. Secrets travel on stdin or in 0600 files,
  never in argv. Never log an email address, token or cookie.

## Fixture contract

`t.platform`, `t.tag`, `t.unique(prefix)`, `t.note(key, value)`.

`t.device(role, platform=None) -> Device`: a freshly claimed, clean machine, nothing installed (SETUP-FAIL if
none). `t.machine(account, role, platform=None, name=None) -> Device`: the same with the build under test
installed, paired to `account` under `name` and Online. Claims are released and the host cleaned afterwards.

`Device` (platforms/base.py): `label`, `os`, `platform`, `name`, `machine_id`;
`sh(script, timeout=60, input=None, env=None) -> Result(code, stdout, stderr, seconds, command)` (POSIX sh;
PowerShell on windows); `pb(*args, timeout=60, input=None, env=None) -> Result`;
`spawn_pb(*args, pty=False) -> Proc` with `expect(regex, timeout) -> Match`, `send(text)`, `kill()`,
`wait(timeout) -> Result`, `text()`; `shell(posix_script) -> argv` runnable **on that device** through
`pb exec` (sh -c on POSIX, the PowerShell equivalent is written by the test as `powershell(...)` when the
syntax differs: use `device.is_windows`); `echo(text)`, `exit_with(code)`; `workdir`, `path(*parts)`,
`write(path, bytes)`, `read(path)`, `exists(path)`, `sha256(path)`; `serve_http(body) -> port` and
`stop_http(port)`; `daemon_stop()`, `daemon_start()`, `daemon_restart()`; `clean_stop(then=None)`, the user's
`pb service stop` with `then(stopped_at)` run the moment it returns; `install_build(manifest)`,
`pair(name, token) -> Result`; `collect(directory, since)`; `cleanup()`.
A row that says a service is running or the daemon is back proves paperboatd's host child (`pb daemon __host`: hostd, the work socket, config sync) too, with
`lifecycle.host_up(t, device)` (`lifecycle.service_running` includes it): `pb service status` asks the daemon only. It
reads `host_state()` (paperboatd.service, the LaunchDaemon `com.pinksaucepasta.paperboatd` or the `Paperboat` service
running, and one `pb daemon __host` process of it; containers: the `daemon __host` process) and
needs the same process 12 s later. Not for states where the host child is not meant to run: unpaired (`--no-setup`, signed
out), stopped by the owner (`pb service stop`) or switched off, a container without `pb daemon --foreground`,
and a non-root container user who only ran `pb login` (a detached user daemon without the foreground supervisor; not checked).
`go_offline(timeout=45, then=None)` switches every Paperboat service of the machine off, `come_online()` brings them
back. `then(stopped_at)` runs the moment the stop command returns. After a clean stop a row asserts Offline with
`lifecycle.clean_offline(t, stopped_at, {surface: probe})`: every surface within `lifecycle.CLEAN_OFFLINE_BOUND`
(10 s), each measured time recorded as the note `offline_seconds_<surface>` (`offline_seconds_<kind>_<surface>`
with `kind=`, for a row that measures two stops; `what=` names the stop in the failure). `lifecycle.wait_offline` (120 s) is only
for an unplanned loss, or to set up a sabotage.

G-25 ends with rollback checks on every platform: `pb update --from` a candidate whose host child exits at once, one whose
host child exits 6 s after it started and one whose host child stays up without ever becoming ready. A row that declares the
need `broken-candidate` makes `run` also build them (`E2E_G25_VARIANT=<host-exits|host-exits-late|host-never-ready>`
runs one alone; each is built, locked and cached under its own name; `fixtures/broken_candidate.py`: one local commit on the builder on
top of the commit under test, built by `build_devices.py`), cached apart under `~/e2e-builds/<sha>/sabotage-*` with a
manifest every other path refuses, exported as `E2E_BUILD_BROKEN`, never published, copied only to that row's machine.
They are always compiled, in the background right after the build under test is known: every cell that does not need them
starts at once, G-25 cells are started last and only when they are built (`build.broken_env`). A cell started without
`E2E_BUILD_BROKEN` builds/finds its candidate itself from the `E2E_BUILD` commit (`build.broken` -> `ensure_broken`,
cached once per commit under the same lock); builders older than `.go-version` are refused before they build.
The installed pb runs the update and its rollback, so the whole row judges the latest published release.
`E2E_G25_ROLLBACK_ONLY=build` installs the build under test instead (published or not) and runs only the rollback
step; its result carries the note `g25_mode` and is no proof of updating from a release.

Linux hosts are reserved whole (`fixtures/hostbudget.py`): before its first claim a cell takes all it will need
(devices on Linux, containers each on its own host, one browser runner) in one go or none, so no cell waits for a Linux
host while holding one. The count comes from the row's `needs` (`devices:N` must be exact; a selftest runs every row
and compares). It queues up to 6 h holding nothing (`E2E_QUEUE_WAIT`), outside its setup and test clocks, then
SETUP-FAIL; waits made while already holding hosts keep the 40 min. Queue file: `E2E_HOST_BUDGET`. Every parent on
the machine must run this code: an older harness still claims one host at a time.

A browser host serves up to `E2E_BROWSER_SLOTS` cells (default 4; 1 = a host per cell), and a reservation counts a
slot. A host with under 8 GB of RAM (`hostbudget.FULL_SLOTS_MEMORY_KB`) serves at most 2, as does any host until the
cell that opened it has read its size. One runner lock per host, taken, renewed and freed under the harness's own
runner session (`hostbudget.SLOT_SESSION`), freed by the last user (dead pids expire). A cell on a shared host owns
only its private directory: the host gets no device cleanup, uninstall check or host logs from it.

`t.account(role='owner') -> Account`: a fresh, verified throwaway account (never `test-NNNN-*`, `fwd-*` or
`+tags`), deleted afterwards. `Account`: `role`, `email` (registered secret);
`api(method, path, body=None) -> (status, json)` with the account's own console session, `path` under
`/api/v1`; `enrollment_token() -> str`; `approve_cli_login(url)`; `machines() -> list[dict]`;
`browser(t) -> BrowserSession` signed in as this account.
An account can only delete itself, so the controller keeps its login (0600, `~/.local/state/pbe2e-golden/accounts`)
until the deletion is proven. Left behind (say its runner ended): `python3 -m e2e.tools.delete_account <ref>` with the
ref the leftover names deletes it from a fresh Linux runner, one at a time. The server has no deletion of an account by
its id, so one with no kept login cannot be deleted this way.

`t.browser(account=None, name='browser') -> BrowserSession`: a Playwright browser on a claimed Linux runner,
signed in when `account` is given. `session.run(script, args=None, env=None, timeout=300) -> dict` runs
`suites/golden/browser/<script>.mjs` and returns its JSON result; a failed assertion in the script
(`fail(message)`) raises `CheckFailed`; screenshots and a HAR are pulled into the cell's evidence.
`session.host` is the runner `Device`.

## The disposable inbox (sign-up codes, sign-in codes)

Browser drivers read sign-up and sign-in codes from a throwaway inbox. With `E2E_MAIL_URL` / `SMOKE_MAIL_URL` set it is our own
Mailpit (any address at the domain lands in it; the domain is the URL's host, or `E2E_MAIL_DOMAIN`); unset, it is mail.tm. The
basic-auth user and password are the `user=` / `password=` lines of the 0600 file `E2E_MAIL_CRED` / `SMOKE_MAIL_CRED` on the
controller; they reach the runner on the driver's stdin as `E2E_MAIL_*` environment of node, never in argv, and are registered secrets.
A message is deleted from Mailpit once the driver has read it (retention is bounded server side as well). Selftest: `test_mailpit.py`.

## G-34: a recipe machine pulls the account's private GitHub config repository

A throwaway account has no GitHub connection (connecting needs a person's GitHub sign-in), so G-34 uses the **operator account**,
which has one: `SMOKE_OPERATOR_STATE` is copied to the cell's browser runner and mints a 1-day API token there (never shared with a
second place), the creator machine signs in with it, and the cell revokes it. Settings (environment, else `~/.config/paperboat-dev/targets.json`
smoke values): `E2E_GITHUB_CONFIG_REPO` / `SMOKE_CONFIG_REPO` (the connected repository; only its short name is used),
`E2E_GITHUB_OTHER_REPO` / `SMOKE_OTHER_PRIVATE_REPO` (owner/name of another private repository of the same GitHub account),
`E2E_GITHUB_CONFIG_SLUG` (owner/name when the owner is not that of the other repository), `E2E_GITHUB_FIXTURE_STATE`. The repository is edited
with git over HTTPS through the controller's own `gh auth git-credential` (no token is read or printed); the cell writes one file
`g34/<tag>.txt` and removes it in cleanup. The machine's own repository grant is asked for with its session (the call `pb config sync validate`
makes) and used by git through a 0600 askpass script; the script prints only exit codes. Every pull revision needs `pb config approve`
(review is mandatory on a pull machine), which the cell does from the creator.

G-34 also wraps three recipe checks of `tools/device-smoke/recipe_checks.py` (run unchanged on the controller, one process, each receipt
its own step): `recipe-lifecycle` (create, list, show, update, rotate, revoke), `recipe-apply:container` (one recipe file with every
section applied once, not again after a daemon restart) and `recipe-install:container` (malformed PB_RECIPE, the one-liner pairs with
no prompt, a rerun is a no-op, tags, reach). Ownership: **OWN** for those three: the smoke makes its own throwaway console account
and fixture containers on `SMOKE_FIXTURE_HOST` and removes them (no cell fixture is needed for them), so they use neither the cell's account
nor its machines. They run last in the row and take `SMOKE_FIXTURE_PB` from the build under test; the one-liner of `recipe-install:container` and the targets of `recipe-apply:container` install the published release through the installer, as the user's paste does (the build under test runs the creator only). Not wrapped: `recipe-install:linux`
(a real runner, installed and uninstalled), `recipe-install:macos`, `recipe-install:windows`, `recipe-apply:windows`; each would not fit
the row's 3600 s bound next to the steps above.

## G-35: a recipe machine gets the vault value system-wide

A creator machine of a throwaway account makes an ENV vault (`pb env init`, `pb env vault create`, `pb env set --value-stdin`) with one
value that holds a space, a quote and a dollar sign, and a recipe `{"env": {"vaults": [<vault>]}}`; a fresh machine pairs with `PB_RECIPE`.
The value must be what every NEW process sees: `pb exec`, an interactive login shell, `pb ssh <machine> -- printenv` (non-interactive),
and a job the service manager starts (`sudo systemd-run --pipe --wait`, `launchctl submit`, a SYSTEM scheduled task on Windows). The container
row runs `pb daemon start`, then `pb env run -- printenv` and `bash -lc printenv`. The vault value is then changed and must reach the machine
within 6 minutes, and `pb uninstall` must remove it from `/etc/environment`, `/etc/profile.d`, `/etc/systemd`, the shared rc files and `/etc/paperboat`
(Windows: the machine environment variable and `ProgramData\Paperboat\env-hook.json`) and leave the platform's leftover check clean.

G-35 also checks the recipe machine list (L7): before the pairing `GET /v1/machines?source=recipe` is empty and the console's machine list shows no
"Recipe machines" tab (`console_machine_tabs.mjs`; a search shows it with count 0); after it `source=recipe` lists the machine once with `recipe` = the
recipe's name, `source=direct` does not, `source=bogus` is 400, and the console lists it under the tab (`?tab=recipes`, `data-machine-tab`, `data-count`)
and not under the default "Machines" tab. `console_machines.mjs` takes `recipe: true` to look for a row under that tab.

On Linux, G-35 also covers the account's own (non-recipe) ENV vault on the creator, a normally paired machine: `pb env set` (personal layer), `pb env hook --install`,
then a new interactive shell, `pb env run -- printenv` and `pb exec` show the value, and after `pb env unset` (with its confirmation code) all three lose it.
`pb ssh` into the same machine is not part of it (a machine does not ssh to itself); the plain-ssh delivery and the scope layers (machine, tag) stay in
tools/device-smoke (`env_ssh_hook.py`, `env_scopes.py`, `env_delivery.py`).

**The ENV checks of tools/device-smoke, wrapped (Linux cell).** `fixtures/envsmoke.py` runs these scripts unchanged, one golden step per script;
a step passes when the script exits 0, its receipt line says `"status": "PASS"` and every key the step names is `true` (a failure shows the exit, the
script's own `detail` and the tail of its output; no value is ever printed):
`env_scopes.py <target> --password-file F --rotate` (personal value, per-machine override, `pb env list`, `pb env unset`, rotate),
`env_revoke_rotation.py <target> --revoke <revokee id>` (a revoke leaves the survivor alone; the rotation re-seals it at a newer fence),
`env_team_scopes.py` (grant, roles, rotation, revoke, reset of a team scope; a paid throwaway team from `teams.create_with_member`, as G-15),
`env_vault_lifecycle.py F RECOVERY` (lock, password, recovery, remove, resume, reset; last, its reset deletes the personal values).
The scripts that drive the local pb are staged on the creator with the device-smoke modules they import; `env_team_scopes.py` runs on the controller and
reaches both pb's through `python3 -m e2e.fixtures.pb_over_ssh <alias>`. Password and recovery files are 0600 files in the devices' own workdirs.
The row now needs `account:2, team, devices:4` (creator, target, a machine to revoke, the member's machine); the other platforms claim the same hosts
(the host budget is per row) and leave the two spare ones unused. `xplat_envscopes.py` and `xplat_vault.py` are not wrapped: they drive a fixed
three-OS fleet (xplat_fleet.py) and a shared vault password in the operator's home, which a cell does not have.
Breaks: `scopes-wrong-target`, `vault-wrong-password`.

## SSO test IdP: the signed-in console session of the SSO user (`fixtures/sso_idp.py`)

No IdP runs permanently. `ensure_sso_state(t)` returns the path of a valid console state (default `~/.config/paperboat-dev/sso-alice.state`,
override `E2E_SSO_STATE` / `SMOKE_SSO_STATE`, mode 600). A saved state is valid while `/api/v1/me` answers 200 with its unexpired cookies;
otherwise one cell (under a file lock, the others wait and reuse it) makes a fresh one: it claims one linuxpool runner (holder text
"sso-idp fixture ..."), copies `realm.json`, `tls.crt` and `tls.key` from `~/.config/paperboat-dev/sso-fixture/` over ssh stdin into a
temp dir (never in a command line), runs Keycloak in Docker there on port 8643 with the realm import and that certificate, opens a local
`ssh -L` to it, and runs `tools/device-smoke/console_session.mjs sso alice` from the IdP-initiated URL (derived from the realm's SAML
client). Chromium reaches the IdP through `--host-resolver-rules=MAP <cert CN> 127.0.0.1:<forward>` and trusts only that certificate's
key (`--ignore-certificate-errors-spki-list`, passed in the `CHROMIUM_ARGS` env of console_session.mjs). The container, the temp dir and
the forward are removed and the runner freed on every exit path. Selftest: `selftests/test_sso_idp.py` (fakes only).

Session lifetime, measured 2026-12-02 from the saved cookies and the server code: the console cookies (`__Host-pb-session`, `__Host-pb-csrf`)
last 720 h (30 days); the server's login lifetime is 30 days, rotated when under 7 days remain. The WorkOS access-token cookie lasts
about 6 minutes, but the console session does not depend on it. A rotation by another user of the same state can invalidate the saved
cookie: `valid()` then fails and the next cell makes a fresh state (about 2 minutes, one runner).

## G-22: config sync, with the device smoke's lifecycle and the console's GitHub refusals

The row's own steps (init, apply, one two-sided conflict, resolve, in sync) run first on the cell's machine. Then two existing
checks run unchanged: `tools/device-smoke/console_github.mjs` on the browser runner with the account's signed-in state (GitHub
shows not connected, Connect GitHub starts an authorization with a fresh state, GitHub accepts the app and its redirect, a forged
`/github/connect` link and a forged `/github/callback` code are refused, nothing connects), one step per PASS/FAIL line; and
`tools/device-smoke/config_sync_lifecycle.py` on the machine, one step per F11-01..04 check (the smoke's own receipt says PASS
for each). The lifecycle runs last: it unassigns the machine and deletes the repositories it connected. Its team default check
needs a team on the account; the row creates one through `teams.create` when the account has none. Wrappers: `e2e/fixtures/smoke_g22.py`
(selftests `e2e/selftests/test_g22.py`). The SSH repository check needs sshd on the machine: a skipped SSH check is a FAIL.

Class: LAST in its cell, not SHARED. The lifecycle unassigns the machine and deletes its repositories, and the team default check buys a team in the Stripe sandbox (`teams.create`) when the account has none. The browser runner is claimed before the machine (a Mac or Windows host is claimed last) and installs Playwright before the first step.

## G-48: Free plan and size limits, and the sign-in rate limit

PL-10, PL-11, PL-13, PL-14, PL-17 and PL-18 (W3-MAP Part A). On one paired Linux machine of a throwaway Free account:
`tools/device-smoke/free_plan.py` runs as-is (PL-10, through `fixtures/smokerun.py`); a public TCP tunnel is refused with
the Pro wording (PL-11); a 129-byte ENV name and a 256 KiB + 1 byte ENV value are refused, while a small value still sets
(PL-13); a 4.9 MiB config file syncs from a local bare repository and a 5 MiB + 1 byte file does not (PL-14); `pb preview
--ttl 25h` is refused naming the 24 h maximum, and `--ttl 2m` closes on time with its URL stopped (PL-18). Every refusal
asserts a non-zero exit, that nothing was created, and that no raw Go error appears in the output.

PL-17 runs last: 15 GETs of `/v1/auth/workos/state` from the machine's network must include a 429 `rate_limited` with a
Retry-After of at least 1 second. That burst blocks sign-in from the host's network for a minute, so the row pauses for it
before cleanup. The client's own handling of Retry-After is not asserted: no sign-in path in the code shows one.

Class: OWN (its own account and machine), with the sign-in burst last. free_plan.py refuses an account that bought seats, so the row cannot share an account with a row that buys a team; the burst blocks sign-in from the host's network for a minute. The ENV vault is set up (`pb env init` and `unlock`) before the ENV step, so the refusals are the limits and not a missing vault. Cell time: about 15-20 min (sync wait up to 7 min, two 5 min preview waits only on failure, 65 s pause).

Not verified live yet: the exact text of the ENV and config refusals (the row checks non-zero exit, no leak and nothing
created), and the config sync's first pull (it waits for automatic pull and fails loudly if a review is required first).

## G-47: daemon restart, host reboot and sleep/wake

Runs on every claimed host and owns its two machines (OWN: it reboots them, so no other row shares them). Three wrapped smoke
checks (tools/device-smoke, copied to the claimed machines by `e2e/fixtures/smoke_g47.py`, or run on the controller for Windows):
`exec_ssh_after_restart.py` (exec and ssh to self and peer, each from its own cold daemon: 5 s and 10 s) for every direction;
`tunnel_reboot.py` on the Windows host (a public tunnel and the machine survive `shutdown /r`; it reboots the Windows host itself,
so its VM and test-host settings come from the smoke configuration, `SMOKE_WINDOWS_SSH` and `PB_SMOKE_WINDOWS_PB` are taken from
the claimed device); and a plain reboot of the Linux or macOS host (`sudo -n systemctl reboot` or `sudo -n shutdown -r now`, then
the boot id must change, the host answers within 6 min, `pb doctor` is healthy within 4 min and exec works again). The reboot is
sent only to a host this cell claimed. Sleep/wake (PL-08) is recorded as `SKIP` in the result notes with its reason, never PASS:
the claimed hosts cannot be put to sleep and woken from the controller. Sabotage switches: `target-offline` (the peer is stopped
before the restart checks) and `reboot-skipped` (no reboot is sent, so the boot id never changes).

Reboot hosts. A pool runner's GitHub job ends when it reboots, so it never comes back. The static host list
(`~/.config/paperboat-dev/static-hosts.tsv`, `name ssh-alias linux|macos|windows [reboot]`) marks the hosts that do with a
fourth field `reboot` (our Azure VMs). A cell of a row with `plan.Row.reboot` (G-47) gets `E2E_REBOOT_HOSTS=1` and is offered
only the reboot hosts of the pool it claims from (no pool runner, warm host or paid VM); every other cell leaves them alone. A
pool with no reboot host (macOS: no paid Mac) is claimed as usual for the restart checks, and the reboot that would strand
the host is never sent: the cell ends SETUP-FAIL naming the reboot as not covered. `e2e run` starts as many reboot hosts of each
pool as the planned G-47 cells hold (Linux cell 2 Linux; Windows cell 1 Linux + 1 Windows; macOS cell 1 Linux), plus any named
with `--azure`, waits for ssh, and deallocates exactly the VMs it started when the run ends, on errors, Ctrl-C and SIGTERM too
(signals are ignored while it deallocates). `<run dir>/azure.json` keeps the VMs started and not yet deallocated: after a hard
kill, `python3 -m e2e azure stop --run-dir <run dir>`. `python3 -m e2e azure status|start|stop [NAMES]` by hand. Only one run
should hold the reboot hosts at a time.

## G-42: accounts: console pages, sign-up, +tag alias refused, deletion

A throwaway account of the row's own signs up through the console (`fresh_account.mjs signup`) and lands signed in. Its address with a
`+tag` is signed up as a new account and must be refused, naming the existing address (`plus_alias_signup.mjs`). Then the same
account deletes itself through Delete account (`fresh_account.mjs delete`, signing in again when the server asks for a recent sign-in)
and the console answers 204 and signs out. The console page checks (`console/scripts` check-layout.mjs, check-answers-readable.mjs,
check-requests-menu.mjs) read the cell's shared account and change nothing. Every script runs on the browser runner, never on the
controller, through `e2e/fixtures/smoke_g42.py`. Classification: OWN (the deletion destroys the row's own account; the shared account is read-only).

## G-54: CLI help matches the reference; refusals name the step and the fix

SHARED (needs `account`, `devices:2`): one signed-in client and one paired target of the cell. Nothing is installed, paired or bought for the row.
The client's `pb --json` lists every command and `pb <command> --help --json` its flags (one `sh` loop on the machine, about 300 commands). Both are
compared with the reference pages of the commit the pb under test was built from (`git archive` of `cli/docs/cli` at the build manifest's commit, not the
harness checkout: the final golden runs a main with pages the checkout may lack; the Options and inherited-Options blocks), and every mismatch is
listed: a command without a page, a page without a command (group pages need a child), a documented flag the CLI lacks, a flag the CLI lacks in the docs.
The refusals (signed out, unknown machine twice, a workspace not joined, a bad flag, a bad subcommand, and last the offline machine)
run in text and with `--json`. Signed out uses a throwaway `HOME` on the client, so the shared account stays signed in. Each must exit non-zero, name what
failed (words per refusal in `refusals()`; the bad flag must name the flag and the bad subcommand the word, so the row FAILs while the CLI answers only
"The command arguments are invalid"), name a next step, carry a snake_case code (`error.code`; `pb exec --json` prints `error_code`), and show no raw Go
error or bare 500. The offline step is last: it stops the target's daemon, and the cleanup starts it and waits for Online. A plan limit is not provoked
(a throwaway Free account is far from its limits); the Go tests keep it. `stale-docs` and `server-unreachable` are the sabotage variants.

## G-62: an edge cut off the control server serves last-good decisions (CHECKLIST F21-17)

Ported from the deleted `tools/device-smoke/staging_edge_outage.py` to the configured test environment (no staging).
The edge is the first release region of the release config (`E2E_RELEASE_CONFIG`, as G-58) whose deployment reports to
the run's configured API (`config.api_url()`); the row refuses (SETUP-FAIL) when none does, when its container is not
running, or when it already carries DROP rules. A preview and a public tunnel on a paired Linux machine serve, then
the edge's container namespace loses its route to the control server for 100 s (tagged DROP rules on the control
address and port only, public traffic untouched; a dead-man timer on the edge host removes them after 420 s whatever
happens to the cell, and the cell lifts them itself at the end). Both addresses are sampled every 2 s and must answer
200 with the marker throughout, the tagged rules must have dropped packets (the cut was real; sabotage
`edge-not-cut` cuts a TEST-NET address instead and fails there), and both serve for 60 s after control returns.
Deleting the preview, then the tunnel, settles each on 404 while the other keeps serving. Class: OWN, once per run
(`core/plan.py`): it disturbs one shared edge's control connection. Helpers: `e2e/fixtures/release_edges.py`
(selftests `e2e/selftests/test_g62.py`).

## G-63: edge idle streams EOF at 115-130 s, busy ones alive at 200 s (CHECKLIST F21-37)

Ported from the deleted `staging_edge_idle.py` + `idle_streams.py` (the holder and origin now live in
`e2e/fixtures/idle_streams.py`, staged onto the cell machines). Precondition, guarded before anything is created:
every edge reporting to the configured API runs with `public_tcp_idle_timeout` of exactly 120 s in its deployment
(the edge default is 1 h); set it and restart the edges (`pbh restart edge`) for the run, and the row refuses
(SETUP-FAIL naming the region and its limit) otherwise. With the TLS route's own idle limit at 90 s, one quiet and
one busy (a byte every 10 s) stream are held on public TCP, on TLS passthrough (origin certificate pinned) and on
private TCP through `pb access` from a second paired machine: the quiet ones must close with a clean EOF 115-130 s
after their last byte, the busy ones must be alive at 200 s with every byte echoed, and an HTTPS tunnel on the edge
answers 200 every 30 s meanwhile. Sabotage `quiet-fed` feeds the quiet streams a byte every 60 s so they never idle
out. Class: OWN. Selftests `e2e/selftests/test_g63.py` (the judge window, the guard, the holder on real sockets).

## G-64: the update floor refuses an old official build (CHECKLIST F14-07)

Ported from the deleted `tools/device-smoke/update_floor.py`. Through the operator API of the configured test
environment (`e2e/fixtures/operator_api.py`; credential file `$E2E_OPERATOR_CRED` / `SMOKE_OPERATOR_CRED`, lines
email/password/authenticator key, read only in the cell process) the row sets the client-update-policy floor to the
newest published release, above the previous release installed on the official machine by the published installer
(as G-25). It refuses (SETUP-FAIL) when a floor is already set, and when the custom machine's build is an official
four-part version (run with `E2E_BUILD_SOURCE=compile` so it is a dev build). Under the floor the official build's
`machine list`, `session list` and `exec` are refused within 180 s with "Update required: Paperboat <floor> or
newer", "no longer supported" and `` `pb update` ``, while `update status`, `update check` and `auth status` keep
working; the dev build works and its doctor health is unchanged. The floor is cleared by a cleanup registered
before it is set, and the official build works again at its unchanged version. Sabotage `floor-not-set` leaves the
floor unset so the refusal step fails. Class: OWN. Selftests `e2e/selftests/test_g64.py` (refusal words, version
keys, TOTP vector, operator calls against a fake opener).

## A golden run in shards

Rows that land after a golden started run as later shards against the same build: `python3 -m e2e run --tests G-42,G-25 ...
--run-dir <its own dir>` with the same `E2E_BUILD_SHA` (the harness may be newer: the row must exist in it). When the shards have
ended, `python3 -m e2e report <first run dir> <later shard dirs...> [--out DIR]` writes one report of every cell (results.json + report.md,
default `<first>/combined`), naming the shards; shards of different builds, or one without results (still running), are refused.
Leftover checks run in every cell as always, so they are in the combined report too.

## G-31: a recording opened from a machine tab, and the team recording smokes

The browser part is as before: a console terminal on the cell's Linux host is recorded after the vault is created, and the machine's
Recordings tab and `/recordings/<id>` play it the same way (locked, a wrong password refused, then the recorded output).

After that the row makes a paid team with a member (`teams.create_with_member`, Stripe sandbox), shares the host with it, granting the
terminal to all members (the share is ended in cleanup), and wraps two tools/device-smoke scripts unchanged, in this order:

1. `recordings_key_rotation.py` (first: it needs a team with no recording key; afterwards the key is valid again): replace, reset, a
   member replaying. It runs on the controller under its own pb client (below) and reaches the member by ssh. A recording starts only
   in the web terminal, so its `--console-start-cmd` is `console_start_bridge.py`, the files conversation `fixture_checks.py` uses;
   the row answers each request with the browser driver `browser/g31_record_start.mjs` (opens `/terminals/<session>` in the owner's
   session, unlocks the vault when asked, clicks Start recording, waits for the REC chip; a refusal is the failed answer).
2. `recordings_lifecycle.py` once per phase (`--only manual`, `exec`, `second`, `rule`, `long`; `exec` is `pb exec --record`, and `rule` also records a `pb exec` run), each phase a golden step, also on the
   controller. `e2e/fixtures/controller_pb.py` copies the build's Linux binary into a temporary HOME, signs it in to the account (the
   approval link is a registered secret) and, in cleanup, logs it out and removes the HOME with the vault password file.
   `e2e/fixtures/recordings_smoke.py` maps a phase to a step: a crash, a non-zero exit, no receipt, a status other than PASS or a
   phase missing from the receipt fails it. `rule` changes the team's record policy and the smoke restores it itself.
3.Classification: LAST in its cell (it buys a team; the team's key is replaced and reset by design). Bound: 30 min (the team bucket
and plan loss moved to G-57 to keep it there).

lftests: `e2e/selftests/test_g31.py` (receipt mapping with failing cases, argv and environment of each phase, hang and non-zero
handling, approval-link parsing, registration) and `test_g31k.py` (receipt mapping, settings, the console-start bridge answers, claim
order, member vault, G-57's first key). Live runs were not done from this worktree.

## G-57: team bucket and plan loss

Its own throwaway account and paid team (`teams.create`, Stripe sandbox, as G-31 buys one), a Linux host shared with it, the owner's
vault initialised and unlocked on the host, and a controller pb client. The team's recording key is made by one console recording
(`e2e/fixtures/first_recording_key.py` through `smoke_g31k.run_local` and the console-start bridge; it must report generation 1,
else a setup failure). Then two steps, in this order:

1. `team_bucket_lifecycle.py` (on the owner's machine from its staged copy, `e2e/fixtures/smoke_g31k.py`): the bucket's
   refusals, a saved bucket, an archived recording that replays from the bucket, `pb team bucket remove`. Its S3 store is the public
   S3 fixture (`e2e/fixtures/s3_fixture.py`): this run's own versitygw, bucket, port and random root keys on one fixed host, at
   `https://<name>:<port>` with a Let's Encrypt certificate that lego issues and renews on the controller by DNS-01 through
   `/v1/test-fixtures/dns` (which also keeps the name's A record on the host). Parallel copies share the host by port: each gateway
   holds a `flock` on one of ports 9440-9449 (open inbound on the host), so ten copies at most; an eleventh is a setup failure.
   Cleanup stops the gateway and removes its data and key files.

Settings: `E2E_S3_FIXTURE_HOST` (ssh alias of the fixed host), `E2E_S3_FIXTURE_NAME` (a name under the test zone),
`E2E_S3_FIXTURE_LEGO` (path to the lego binary), `E2E_FIXTURES_TOKEN_FILE` (the fixtures endpoint's token, a path, never printed),
optional `E2E_FIXTURES_URL` (default `<api>/v1/test-fixtures`) and `E2E_S3_FIXTURE_STATE` (certificate and record ids, default
`~/.config/paperboat-dev/s3-fixture`). Each also reads `smoke.SMOKE_<same suffix>`. A missing one is a setup failure naming it.

2. `recordings_planloss.py --plan-stays-lost` (F25-03, LAST: it ends the team's plan; `e2e/fixtures/planloss_g31.py`): once the
   smoke has a recording running and prints `armed`, the team's Stripe sandbox subscription is cancelled at once (DELETE, no
   proration) by `stripe_sandbox.py cancel-team` on the billing rows' key host (`SMOKE_STRIPE_SANDBOX_HOST` /
   `SMOKE_STRIPE_SANDBOX_KEY_FILE`; only the path is passed). The smoke waits up to 5 min for the webhook to end the plan
   (`team_plan_required`) and requires a new start refused; the recording is then read with the read-only SQL tool: kept (ended, a
   segment or more) and ended at the loss. Sabotage `cancel-not-sent` skips the cancel and must fail. Cleanup is unchanged: deleting
   the owner deletes the team, and account deletion skips a subscription already cancelled.

Classification: LAST in its cell (it buys a team and ends its plan). Bound: 45 min = measured worst case (team purchase 5-8, archive wait up to 25 because a machine told "no bucket"
asks again after 10 min, plan loss up to 8, about 38) plus margin; set from the measured time after the first live run.

Selftests: `test_g31pl.py` (the Stripe cancel fences, the receipt and recording-row verdicts, the step with a mocked smoke, the
sabotage) and `test_g31k.py` (G-57 registration, step order, claims first, first key).



## G-58: the console terminal keeps every line while its edge restarts (one cell per run)

Restarts a **production** edge, under the coordinator's authorization of 2026-12-09: only the edge container the test
terminal goes through, never a relay, a drain, the database or the server, and once per E2E run: `core/plan.py` marks the
row `once`, so `e2e plan --copies 3` and `e2e run --copies 3` schedule `G-58 linux #1` only. Not run from a worktree.

    python3 -m e2e run --tests G-58 --platforms linux --copies 1

1. A console terminal on the cell's paired Linux machine (as G-10), attached, echoes. The browser ticket's `edge_node_id`
   is the session's edge; the controller finds the release region whose edge container carries that node id
   (`PAPERBOAT_SENTRY_NODE`, the only env line read) on every region of the release config
   (`E2E_RELEASE_CONFIG`, default `~/.config/paperboat-release/release.json`, shape `deploy/release.example.json`). It
   refuses (FAIL, nothing restarted) when the ticket names no node, no region runs it, or it is the only edge found.
2. `for i in $(seq 1 400); do echo "edgeseq-<tag>-$i"; sleep 0.5; done` runs in the shell; the edge's logs
   (`pbh logs edge --since 30m`) go to `evidence/g58/` first, then `pbh restart edge` on that node, with the page open.
3. The page is attached again within 120 s; after the printer ends: reconnects and replays grew, `data-terminal-gaps` is
   0, `el.paperboatTerminalText()` of `.terminal-host` holds `edgeseq-<tag>-1..400` exactly once and in order (the first
   missing ranges and duplicates are named), a marker typed after the reconnect echoes, no `denied`/`closed`/
   `transport-error` phase, no 5xx. Only these hooks are read (L7's replay change), so the row fails until that change
   is deployed.
4. The edge runs, its `/metrics` says `paperboat_reporting_enabled 1`, and its log since the restart has no control, attach
   or carrier failure (`deploy/check-edges.sh`'s counts; saved as evidence); every region canary (`history.jsonl` on
   each vantage host) has a green run started after the restart within 10 min. Red runs in the window are kept in
   `evidence/g58/canary-blips.json` and noted as caused by this row.

The driver (`browser/g58_edge_term.mjs`) and the body hand over through files in the session's output directory on the
browser runner: `edge.json` -> `go` -> `printing` -> `restarted` or `abort`. Sabotage `printer-skips` leaves out line 7 and
must fail. Selftests: `test_g58.py` (refusals, logs before the restart, the exact commands per host, gap reading, one copy).

## G-19 sweep: every console page loads, throws nothing and does not loop

After its first-session pages, G-19 opens every console route (`browser/sweep.mjs` `ROUTES`: the routes of `console/lib/sections.ts`, the
machine tabs, `/settings/api-tokens/new`, `/account`, `/account/delete`; four pages at a time, each in its own context with the session) and
leaves it idle for 30 s. Each page must settle with no error-boundary text, no uncaught `pageerror` and no 5xx, and its `/api/` requests are
judged by `judgeIdle`: `polling.mjs` `judgePolling` (no shared poll faster than every 3 s) plus, per endpoint, at most 3 fetches for the load and
one per documented poll interval. The documented polls are the table `POLLS` (path, seconds, source file, pages), one row per `refetchInterval`
in `console/`. Only loads, crashes and loops are checked; page actions are a person's check. Pages that need a created preview, tunnel,
recording or terminal session are listed with the reason in `NOT_SWEPT`. `e2e/selftests/test_g19_sweep.py` fails when `sections.ts` or
`console/app` gains a page, or `console/` gains a poll, that `sweep.mjs` does not list. `tools/device-smoke/console_all_pages.mjs` (read-only
walk of check-all-pages.js in one page by client-side navigation: error text, dead links, raw text, empty states) is not wrapped: it has no
per-page crash, 5xx or request count and no idle window.

## G-36: access (private local access, policy file and deny rule, machine tags, scoped tokens)

This row wraps the device-smoke checks instead of porting them (`e2e/fixtures/smoke_g36.py`): each script runs unchanged against the cell's
own two throwaway accounts (owner, team member) and machines, and every check line it prints is one golden step. Hosts: a Linux peer (the
target), a Linux token holder, a Linux teammate signed in as the member, and the machine under test (Linux, macOS or Windows; claimed last).
A paid team with the member is made first (`teams.create_with_member`, a Stripe-sandbox purchase), so the row is LAST in its cell, not SHARED.

| Group | Smoke script | Runs |
|---|---|---|
| local access: `https://<port>.<machine>.<domain>`, `https://<machine>.<domain>:<port>`, raw TCP on the 127.100.x address, `pb access machine --listen` | `local_access.py --controller local --only ...` | copied to the machine under test, run there (Windows: from here with `--controller windows`) |
| `pb access tunnel` by route and by tunnel id, refusals, help | `tunnel_private_access.py` (Windows: `tunnel_private_access_windows.py`, which makes its own tunnel) | the row makes a private tunnel with a tcp_private route to an echo server on the peer, the script runs on the machine under test |
| `pb policy` get/set/test/explain/versions/restore/schema, `pb api-token` create/list/revoke | `policy_cli.py` | on the machine under test |
| `pb machine tag`, `pb machine list --tag`, `pb status` | `machine_tags.py --owner-cmd 'bash -c'` | on the machine under test |
| scoped API tokens (one machine, one tag), attribution, end | `policy_token.py` | from here, owner = machine under test over ssh, token holder = the holder machine |
| deny rule (team): no rule refuses, grant allows, deny refuses again, explain names the rule | `policy_team.py` | from here, owner = machine under test, member = teammate |

After `policy_team.py` has restored the policy and unshared the machine, the row shares and grants again and the member runs a command
(allowing again restores access). The F18-07 team-ENV checks of `policy_team.py` need a team vault this row does not make; they are not judged.
Windows: `SMOKE_WINDOWS_SSH` / `PB_SMOKE_WINDOWS_PB` are set from the cell's own runner. Sabotage: `target-offline` (peer switched off before the
access checks), `owner-logged-out` (the machine under test signed out before the policy, tag and token checks).

## G-37: sessions and managed SSH (linux)

Wraps the device-smoke checks unchanged (`e2e/fixtures/smoke_wrap.py`), against the cell's own throwaway account and its two Linux hosts;
one step per smoke check. On the client machine (the smoke tree is staged in a private directory, the device's own `pb` is the build
under test): `session_lifecycle.py --check manage` (rename, close, delete by exact id) and `--check replay`, `session_sharing_lifecycle.py`
(the cell's own paid team, bought in the Stripe sandbox as G-23 does: share as viewer and interactive, participants, shared catalog,
unshare) and `ssh_doctor_lifecycle.py`. From the controller, against the client's host (it needs docker and the `test-systemd` image, built
from `tools/device-smoke/test-systemd.Dockerfile` when missing): `ssh_forwarding.sh` (-L, agent, no X11), `ssh_refusals.sh` (sshd stopped,
machine paused, service stopped), `ssh_live_revoke.sh cli` (revoke ends open sessions) and `ssh_other_user.sh` (OS user `bob`, created inside
the target container, so nothing is made on the pool host). The scripts' own `cleanup_test_account.py` edits the shared test account in the
production database, so the cell runs them from a private copy with a no-op in its place; the account's deletion removes the machines.
Not covered by the smoke logic, so not claimed: a guest account joining a shared session, ssh -R and -D, macOS and Windows targets.
Sabotage: `target-offline`, `build-missing`.
## G-39: machines and teams, by wrapping the device-smoke scripts

G-39 does not repeat the logic of `tools/device-smoke`: each script runs as it is and what it reports becomes one step
(`e2e/fixtures/smoke_g39.py`). On the cell's own machines the scripts are staged like smoke.sh stages them (`stage_fixtures.py`, a private
directory removed with the cell) and run as the device under test (`PB_SMOKE_ALLOW_REAL_HOME=1`, SIGINT before the kill); on the
controller they run as subprocesses. A step passes on exit 0, no `FAIL` line or receipt, and the script's own PASS receipt.

| Part | Script | Runs on |
|---|---|---|
| machine rename, availability (keep-awake), capabilities, settings | `machine_lifecycle.py` | the owner's machine |
| `pb reset` then `pb pair` (+ the old record checked from the other machine in between), revoke | `reset_lifecycle.py`, `machine_lifecycle.py revoke` | the peer, then the owner's machine |
| team commands and the refusals of one account alone | `team_commands.py` | the owner's machine, on a team the cell buys (as G-23) |
| invite/accept/decline/cancel, role, remove, leave, transfer ownership | `teammate_login.py`, `team_lifecycle.py --roles` | the owner's machine; the second account is a profile signed in with its 1-day token |
| roles, machine access in the personal log, audit search and export, HTTPS and S3 streaming | `team_business.py --parts business` | the controller, against two machines of the cell's owner, on a second team the cell buys (never shared) |
| SSO/SCIM status, setup links, Require SSO review/confirm, exempt, group-role map | `team_business.py --parts identity --identity-commands` | the controller, through a profile of the SSO team's owner (1-day token) on the biz peer, under the SSO team lock |
| share/grant/approval/attach/transfer of a team machine with two accounts (not its suspension section: it writes the server database) | `team_two_account.py` | the controller, against the owner's machine and a fifth machine of the second account |
| one pb per computer (F23-01): operator and root use it, a second OS user without administrator rights is refused | none (`fixtures/one_pb.py`; G-05 runs it on macOS and G-06 on Windows) | the owner's machine, with a throwaway user |
| team billing: seats, invoices, cancel, yearly, top-up, refund, failed renewal | `billing_checks.py` through `fixture_checks.py <name>` | the controller (two chains, beside the rest of the row); Chromium runs on the cell's browser runner (`remote_chrome.sh`) |

SSO sign-in and Require SSO: `sso_windows.py` needs a Windows device and a controller browser, so the same sequence runs on a Linux device
(`e2e/fixtures/identity.py`): `pb login` approved in the SSO user's console session, `pb team get` as that user, then a non-SSO member refused
with `team_sso_required` while Require SSO is on, working when exempt and when it is off. The owner's side is an isolated profile with a 1-day token.
The Windows run of `sso_windows.py` itself is not part of this row.

The SSO team (`E2E_SSO_TEAM` / `SMOKE_SSO_TEAM`, default `paperboat-smoke-sso`: the operator's team whose WorkOS organization has the fixture
IdP's SAML connection and the verified domain, with the SSO and SCIM add-ons) is the only fixture the copies share. Its steps run under one
lock on the controller (`smoke_g39.team_lock`, an flock every cell process takes), so copies run at the same time and take turns only there:
JIT provisioning on (the API; the SSO user becomes a member by signing in), the cell's second account invited and accepted with
`pb team accept`, the identity parts, SSO sign-in, Require SSO, the as-found check; a cleanup takes the second account out again and turns
Require SSO off. The SCIM group-role map needs a directory with a group on that organization (WorkOS: Custom SCIM v2.0, seeded with
`tools/device-smoke/scim_idp.py`). Under the same lock, a throwaway directory user (no Paperboat account, `<cell tag>` name, deleted in
cleanup) joins finance mapped to billing and is held as an invitation with that role within the sync bound (90 s: the 5 s WorkOS event
poll plus event delivery and one reconcile); leaving finance drops the mapped role, suspending the directory user cancels the held
invitation, and the group map is restored as found (`fixtures/identity.py:directory_provisioning`, F19-05/06).

The smoke's non-throwaway fixtures are read through settings (environment, else the operator-local `~/.config/paperboat-dev/targets.json` smoke
values), copied once to the cell's own browser runner and never to a device: `E2E_SMOKE_TEAM` / `PAPERBOAT_SMOKE_TEAM` (the paid team),
`E2E_SMOKE_OPERATOR_STATE` / `SMOKE_OPERATOR_STATE` (its owner), `E2E_SMOKE_MEMBER_STATE` / `SMOKE_MEMBER_STATE` (a non-SSO member),
`E2E_SSO_STATE` / `SMOKE_SSO_STATE` (the SSO user's console session; made from the IdP fixture in `~/.config/paperboat-dev/sso-fixture` with
`console_session.mjs sso <user> <fixture.json> <out>`; no default), `E2E_S3_IMAGE` / `SMOKE_F19_S3_IMAGE`. The audit stream's S3 store is a versitygw
container on the host of the smoke owner's first machine (`--network host`, port 7070 on loopback); its keys are `~/.f19-s3ak` and `~/.f19-s3sk` on the
controller, read by path, registered as secrets and written to 0600 files on that machine only. Cleanup removes the container and the key files,
turns Require SSO off on the SSO team and removes the staged scripts. The billing checks need `SMOKE_STRIPE_SANDBOX_HOST` and
`SMOKE_STRIPE_SANDBOX_KEY_FILE` (the host that holds the key; the key is never read here): without them the row is SETUP-FAIL naming both.
They make their own throwaway accounts and need `SMOKE_FIXTURE_HOST` and node on the controller; their Chromium runs on the cell's browser runner.
Sabotage: `foreign-team` (team_commands.py on a team the owner does not own), `sso-not-enforced`, `store-down`,
`directory-map-cleared` (the finance group-role map is cleared before the throwaway directory user joins finance, so it is not held with role billing).
Shared-setup rule: the accounts, the two owner machines, the team and the browser runner come from the harness fixtures in `needs`; the smoke
owner's two machines are paired through `devices.provision`. The team-machine transfer and removal, `pb reset`, the re-pair and the revoke run last. The row needs five Linux machines (`devices:5`). Classification: LAST.


## G-52: pb switch between Personal and a team, pb auth, pb setup recovery, pb reset then pb pair

The row wraps four device-smoke checks on the cell's own account and machine (`e2e/fixtures/smoke_g52.py`, the smoke files copied
with `smokerun.stage`): `workspace_lifecycle.py` (switch to an empty team and back: no personal machines or environments there, the
enrollment unchanged), `setup_recovery.py` (`sigint`: Ctrl-C at the admitted checkpoint; `network`: the server connection cut mid-pair;
both must recover the same machine identity, Inbox and a healthy doctor), `auth_lifecycle.py` (logout revokes the session, signed-out
commands say `pb login`, a browser approval signs in again) and `reset_lifecycle.py` (`reset`, then `pair`: a wrong hostname is refused;
the new record keeps the name and local address, the old record is gone, the Inbox file stays).

The workspace check cannot buy its own team (`pb team create` opens a paid Checkout), so the row buys one in the console
(`teams.create`) and passes it as `PAPERBOAT_SMOKE_TEAM`; the account's deletion removes it. The machine runs the checks with its
real HOME (`PB_SMOKE_ALLOW_REAL_HOME=1`, the device under test). `auth_lifecycle.py` waits for a browser approval: it runs detached on
the device, its approval link is approved as the owner (`approve_cli_login`), and its receipt is read when it ends.

The row is LAST: the network cut, the logout and the reset sign the shared machine out or change its setup, so they run after the
non-destructive checks, and the machine is signed in as the owner again before the row ends (also in cleanup).

Not covered by this row: the `pb setup` options (`--name`, `--ssh-port`, `--recovery-output`, foreground)
have no smoke check on main beyond the interrupted and recovered setup above; `auth_lifecycle.py`'s signed-out commands run after its
logout on the shared machine rather than under a throwaway HOME, because the check's own logout is what makes them signed out.

Smoke fixes made for this row: `workspace_lifecycle.py` called `pb auth switch`, which no longer exists (the workspace switch is the
top-level `pb switch`).

## G-51: billing edge cases (wraps the billing smoke checks)

G-51 is an OWN row: every wrapped check must start from a Free account and buys, cancels, lets a renewal fail or removes seats, so it makes
its own throwaway accounts (the smoke's `fresh_account.mjs`, `final-<hex>@`, deleted at its end) and cannot share the cell's account or paid
workspace; its `needs` is one Linux host only. It runs `tools/device-smoke/fixture_checks.py <check>` unchanged on the controller (six checks,
at most three at a time), with `SMOKE_FIXTURE_HOST` = the cell's own Linux host (Docker, `sudo -n docker`), `SMOKE_FIXTURE_PB` = the build under test for that
host's architecture, `SMOKE_RESULTS_DIR` = `<cell>/smoke`, and the Stripe sandbox settings by name (`E2E_STRIPE_SANDBOX_HOST` /
`SMOKE_STRIPE_SANDBOX_HOST`, `E2E_STRIPE_SANDBOX_KEY_FILE` / `SMOKE_STRIPE_SANDBOX_KEY_FILE`; the key is never read here). One step per check maps
its receipt (`{"check","status","detail"}`, a missing receipt or a `LEFT BEHIND` detail is FAIL): `billing-declined-card` (PL-30),
`billing-renewal-failure` (PL-31), `billing-topup` (PL-32), `billing-team-lifecycle` (PL-33 seats), `billing-usage-categories` (PL-34, which runs
`usage_categories.py`), `billing-sandbox-purchase` (PL-35). Seven more steps read the check's step log for today's billing changes: the seat
reduction surviving cancel then keep-plan (L37), the Seats section's scheduled seat count while cancelling, after keep-plan, right after
Remove seats and after a reload (L38), and an abandoned Checkout neither blocking a new one nor staying payable (L38). A timeout interrupts the
smoke with SIGINT so it deletes its own accounts and containers; the last step lists `fx-*` containers on the host and the cleanup removes them.
`e2e/selftests/test_g51.py` fails when a step name the row reads is renamed in the smoke.

## G-40: pb exec stops on --timeout and Ctrl-C, runs 30+ minutes, pb ping and pb wait

    python3 -m e2e run --tests G-40 --platforms linux --copies 1                       # ~40 min: one command runs 1801 s

Wraps three checks of `tools/device-smoke` unchanged, run against the cell's own account and machines through
`fixtures/smokerun.py`: `exec_cancel.py <target>` (a sleeping remote python is stopped by `--timeout 15s`: exit 124, one `exec_timeout`
event; by a real Ctrl-C: exit 130, one `exec_canceled` event; the remote pid is gone), `exec_lifecycle.py <target> --check readiness`
(`pb ping --count 2 --json` twice with path and timing, `pb wait --for runtime|transport|ssh` each `ready`) and
`exec_long.py <target> --seconds 1801`. One step per check; each passes on exit 0 plus the check's own receipt line.
On Linux and macOS the checks and the files they import are copied to the client machine and run there with its python3 (they drive the
installed pb and read its `machine-registration.json`); on Windows they run on the controller and reach pb.exe over ssh as the smoke suite does.
macOS and Windows run both directions with a Linux peer; the long command runs in the first direction only. Not wrapped: the output, stdin
and 50+10 repeated-exec checks of `exec_lifecycle.py` (F4-01, F4-06 stay with G-12 and the smoke suite).

## G-44: shell completion

    python3 -m e2e run --tests G-44 --platforms linux --copies 1

Wraps `tools/device-smoke/completion_lifecycle.py <target>` the same way: the four scripts (`pb completion bash|zsh|fish|powershell`)
generate, the platform's shell accepts its own (bash registers `pb`; zsh and fish are syntax-checked when installed; PowerShell on the
Windows device completes `pb ex`), `pb __complete ''` offers the main commands and the machine's name follows `exec`, `connect`, `ssh`,
`ping` and `machine revoke`. Both directions on macOS and Windows. The names come from the client's own daemon, so the step first waits (up to
2 min) until `pb __complete exec ''` offers the target; a Linux client needs `bash-completion` installed (the check loads it before sourcing the
bash script), else the cell stops in setup naming the package. Sabotage `daemon-stopped` stops the client's daemon, so no names are offered.

## G-46: the control plane is unreachable on the cell's own hosts

Wraps the existing outage smoke as it is (`tools/device-smoke`: `control_outage.py`; `control_outage_mac.py` / `control_outage_windows.py`;
`update_outage.py`), one step per smoke check, against the cell's own throwaway account and hosts. Claims a Linux docker host and the machine
under test (a Mac or Windows machine is claimed last). Linux: three containers on the host are paired (`control_outage.py setup`), the drill runs,
the subject (a real Linux machine) loses its route to the API addresses by its own iptables (lifted by its own timer and by cleanup) and a
control-plane action (`pb machine add`) must fail in words with no Go error, then `update_outage.py`. macOS and Windows: two containers
(`tools/probe/canary-setup.sh`), then `drill`, `revoke`, `revoked` and `update_outage.py`. Enrollment tokens are minted on demand by a loopback
server in the cell's process (never on a command line). The cut is the smoke's own and only touches the cell's machines and containers, for the
API addresses; the shared server, edges and relays are never stopped, drained or redeployed.

    E2E_G46_OUTAGE_SECONDS=660 python3 -m e2e run --tests G-46 --platforms linux --copies 1     # 660 s is the default (ten minutes)
    python3 -m e2e run --tests G-46 --platforms linux --copies 1 --break G-46:plane-not-cut      # must FAIL

Not run, and recorded in `result.json` notes: `ssh_control_outage.sh` (enrols its containers from a signed-in operator CLI and cleans up as the
operator) and a server redeploy (would restart the real server). Linux does not run `control_outage.py revoke` (the drill revokes `r`; a second
fresh `r` would be a second setup). Class: **OWN** (a network cut on its hosts).

## G-45: network drop, a 5 minute blip and UDP blocked (Linux; the blip and the relay refusal also on macOS and Windows)

Wraps three existing device-smoke checks, run as they are on the client machine of the cell's own pair (`e2e/fixtures/smoke_g45.py`),
against the cell's own throwaway account and two Linux machines. The cuts happen only on those machines: the client (`network_drop.py`
with `--drop-seconds 30`, a held terminal: same shell, every line once; `net_blip.py` with `--down-seconds 300`: exec and a native terminal
back within 30 s, `pb doctor` not healthy while down, and the daemon's own record of the recovery: a `peer_stream_opened` diagnostics event
(category `stream_open`, outcome `success`, written by `cli/internal/localdaemon/peer_stream.go:172` when a peer stream opens) dated after the
network returned; none can open while it is down. The step message and the transcript carry the measured seconds) and the target (`udp_blocked.py`: outbound UDP blocked except DNS and 443, exec must
still work over TCP within 90 s). The row is OWN: it cuts networks, so it owns its two machines.

**Forced relay refusal (the last step).** A plain blip never makes every relay refuse, so `net_blip.py --refusal-helper` forces it: while the
whole-client cut holds, `cli/tools/net-blip-refusal` rotates and restores the client CLI's own endpoint key through the registration API (the
relay floor rises, the daemon's cached grants are refused), then the cut is narrowed in one nft transaction (`host_cut.sh`, `PB_CUT_REPLACE=1`) to the
API addresses only, so the daemon cannot fetch a fresh grant. The API stays blocked until the typed diagnostics event `relay_admission_denied`
(category `peer_transport`, warning, written once when the fence is entered, `cli/internal/peertransport/tailnet/regional_recovery.go:911`,
`relay_admission_events.go`) is read from the daemon's diagnostics; it is then released. The step needs `relay_admission_restored` (info, written when the
fence clears) within 120 s of the API release (the fence asks for a fresh grant on a 2 s to 60 s jittered backoff: about 10 to 20 s, worst case about 90 s),
exec within 30 s and a native terminal within 30 s, and the plain blip's recovery event as well. The row needs a build that writes these events
(commit 79948aa43f, branch t3/relay-fence-recovery-retry): on an older build the step fails with the counts it saw. On Linux the helper
runs in a transient system unit (`sudo systemd-run --uid`), outside the cut cgroups; it is built from the controller's HEAD on a build machine
(`build.claim_builder`) and copied to the client. Linux machines with systemd units only.

**macOS and Windows** (the row is `platforms=P.HOSTS`; the cell's runner is the client and a Linux peer the target, `common.pairs`). Only the two
`net_blip.py` steps run there: the plain 5 minute blip and the forced relay refusal, asserting the same typed events (`relay_admission_denied` once on
fence entry, `relay_admission_restored` within 120 s of the API release; the fence is shared Go code, no OS tags, `localdaemon`/`peertransport`).
`network_drop` and `udp_blocked` are the Linux row's steps: on the other platforms the result carries the notes `not run: network-drop` and
`not run: udp-blocked` with the reason (never a silent pass). The checks and the refusal helper (`build_helper`: GOOS/GOARCH of the device, built on a
build machine) are staged as on Linux; a Windows device gets the helper as `net-blip-refusal.exe` in its workdir and runs its checks from the
controller (`smokerun.run`, `SMOKE_WINDOWS_SSH`, `PB_SMOKE_WINDOWS_PB`: `winhost.py` drives it).
- *macOS*: the whole-client cut is the pf anchor of `network_drop.py` (`block ... user <uid>`; the controller's SSH and a runner's agent pass by their
  own established connections). pf matches a user or a group, not a program, and the helper must run as that user (the CLI token is in that user's
  login keychain, which a macpool login can open), so for a forced run the anchor first passes the helper by **egid**: `pass out quick ... to <API
  addresses> group 1` and DNS, ahead of the block (`pf_helper_rules`); the helper runs as the user with egid `daemon` (gid 1, which no pb process has;
  `sudo env python3 -c 'setgid; setuid; exec'`, `DROP_TO_HELPER`). It rotates and restores the endpoint key through the API, then the anchor is
  replaced in one load by the API-only block (`pf_api_only`, which first requires that the whole cut dropped packets), held until `relay_admission_denied`
  is read, then released as on Linux. Every exit path releases the anchor, and a root `sleep; pfctl -F all` lifts it by itself.
- *Windows*: Windows Firewall cuts `pb.exe`'s traffic only (`device.cut_client`), `device.cut_network` then keeps only the API addresses blocked
  while `net-blip-refusal.exe` (not `pb.exe`) runs, with the same event counts. The held-terminal drop needs a container peer (`SMOKE_PEER_CUT`) and
  `udp_blocked.py` has no Windows path: both stay Linux steps.

The mid-ssh cut of PL-01 is not in any of the three checks.

## G-60: DNS down, the kept verified address carries the machine (linux)

`shared/dnscap` keeps the address a fixed host last answered TLS at (dialed at once for a day, refreshed in the
background after 10 minutes) and `cli/internal/dnsfile` persists it in `dns.json` between processes. The row pairs
two machines, warms the kept addresses (`pb team list`, `pb ping`), then drops DNS on the subject itself: an nft
table (`pbe2e_g60dns`, output and input chains, tcp/udp port 53) armed with the machine's own 900 s removal timer,
the `netblock.py` pattern narrowed to port 53 so it also catches the loopback stub resolver. A fresh lookup of the
API host must fail; the daemon is restarted under the drop and must come back (host child up), answer a fresh
daemon-to-API call (`pb team list`) at the kept address and `pb ping` its peer. Classification: OWN, a privileged box
(the nft drop is in its own network namespace). Linux only: no port-53 drop mechanism for macOS or
Windows exists in the harness. Sabotage `kept-address-blocked` also blocks the API host addresses (`netblock`)
while DNS is down, so no kept dial can land and the step must fail. Selftests: `test_g60.py`.


## G-61: a stored send to an offline teammate arrives byte-equal on accept (linux, F25-08)

When the destination is a teammate's machine and the team bucket holds files (`pb team bucket set --use-files`),
the server decides the send is stored (`teaminbox.routeTx`): the sender seals the file list, uploads ciphertext
parts to the team bucket and exits with a stored pending receipt; the recipient machine need not be online
(`cli/cmd/pb/send_stored.go`). The row buys a team (`teams.create_with_member`), shares the member's machine into
it with `files` granted to the owner, connects this run's S3 fixture store as the team bucket with `--use-files`,
takes the recipient machine offline and sends from the owner's machine: the receipt must say `stored: true`,
`status: pending`, and nothing may be written on the recipient. The recipient comes online, lists the pending
request by the receipt's id, approves it (the approving machine pulls the parts), and the file lands in its Inbox
with the sent sha256; the request is then no longer pending. Classification: OWN (its own team and fixture store;
a privileged box: the sabotage block is in its own network namespace). Linux only. Sabotage `bucket-unreachable` blocks the fixture
store's address on the sender (`netblock`) while the stored upload runs, so the send must fail at that step.
Selftests: `test_g61.py`.
