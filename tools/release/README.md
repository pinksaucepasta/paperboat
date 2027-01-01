# release

## What it is

The gated release: one command that tags a version, waits for its builds, puts it on the servers step by step and
publishes it. Every step is checked, and a red step is rolled back. People who run their own Paperboat do not need it:
[`pbh`](../../helper/README.md) installs and updates theirs.

## How it works

### Release deploy

`tools/release/release.py <version>` runs on a machine that stays on, from a checkout of `origin/main`. Running it again
continues where it stopped. Its phases (`release_chain.py`):

1. **ci**: the `CI` check of main's newest commit must be green.
2. **tag**: pushes the tag. Its run of `.github/workflows/release.yml` builds the programs, the Android app and the images,
   rehearses this whole deploy (`release-rehearsal.sh`), puts the previous release against the new one
   (`tools/release/skew.sh`) and creates a draft release. Nothing is public yet.
3. **build**: waits for that run.
4. **next**: signs the release into the `next` channel, which only machines routed to it follow.
5. **deploy**: the steps below.
6. **fleet**: every public version endpoint must report the new commit (`tools/release/check_fleet_deployed.py`).
7. **publish**: signs the release into the stable channel and marks it as the latest.

The deploy takes a lock, then runs these steps. Later steps do not start after a red one.

| Step | What it does | When it is red |
|---|---|---|
| backup | checks that the database's backup works and is recent | stops, nothing changed |
| migrations | `migration_check.py` on the migrations since the serving commit | stops, nothing changed |
| server | `pbh apply` starts the new server beside the serving one and moves users over in shares | every request goes back to the serving server |
| regions | one region after the other: new relay and edge, then the checks stay green for a while | that region gets its previous images back |
| console | the console command of the configuration | the old console keeps serving |

Exit 0: done. 1: red and rolled back. 2: a rollback or a migration after the switch failed, a person must act. 3: refused
before any change.

The checks (`direct_checks.py`) ask the configured pages and every relay and edge at its own address. One is red only when
it fails in four rounds over about a minute. The server's own 5xx count is watched as well.

### Migrations and rollback

During an upgrade the old and the new server share one database, so a migration must keep the old server working. One
that does not, such as a dropped column, starts with the line `-- +paperboat post-deploy` and runs after the old server
stopped. `migration_check.py` refuses a migration that needs that line and lacks it.

A rollback never changes the schema back. The old server keeps serving on the new schema, which the skew check has proven.
A restore of the database is never automatic: the release prints the restore point for it.

## Run it

```sh
python3 tools/release/release.py <version>                                   # the whole release
python3 tools/release/direct_checks.py ~/.config/paperboat-release/release.json   # only the checks, changes nothing
```

`gated_deploy.py` deploys a server or an edge alone with the same checks and the same rollback.

## Test it

```sh
python3 -m unittest discover -s tools/release -p 'test_*.py'
tools/release/release-rehearsal.sh     # a whole deploy, three times, on a throwaway Linux machine with Docker: it changes the machine
```

## Settings

Copy `release.example.json` to `~/.config/paperboat-release/release.json` and fill it in. It names the hosts, commands,
checks and waiting times; no secret belongs in it. `status.example.json` is the configuration of `status_report.py`, which
sends the results to the [status page](../../status/README.md).

## Layout

| Path | What |
|---|---|
| `release.py`, `release_chain.py` | the deploy steps and the phases around them |
| `gated_deploy.py`, `check-edges.sh` | the deploy of one server or edge |
| `direct_checks.py`, `status_report.py`, `host_report.py` | what is checked and where it is reported |
| `migration_check.py`, `main_commit.py` | refuse an unsafe migration, and a commit that is not on main |
| `release-rehearsal.sh`, `fresh-host.sh` | the rehearsal and its throwaway node |
| `skew.sh`, `api_compat.py` | the previous release against the new one |
| `check_fleet_deployed.py` | every public version endpoint reports the new commit |
| `release-version.sh`, `console-sourcemaps.sh` | the version format, the web apps' source maps |
| `check-candidate-set.sh`, `create-github-release.sh`, `sign-checksums.sh`, `add-file-schemas.sh`, `upload-release-assets.sh`, `verify-release-assets.sh`, `origin-identity.sh`, `validate_endpoints.py` | steps of `release.yml` (and the TUF workflows) that more than one job runs |

## Licence

MIT, see [LICENSE](../../LICENSE).
