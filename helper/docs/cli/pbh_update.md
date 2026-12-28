## pbh update

Update pbh and what it runs here to the latest (or --to) signed release

### Synopsis

Update this host to the newest signed release, the same way the Update button of the console or the admin panel does: the
release is downloaded and verified against the signed release metadata before anything changes, and the
previous version is restored (with the exact error shown) when the new one fails its health check. Shows
the current and the new version and asks to confirm on a terminal; --yes skips the question; --to VERSION takes that signed
release instead (an older one goes back). Needs root (it re-runs itself with sudo).
On a server installation the new server starts beside the serving one, with no gap for users:
  1. the new server's own configuration check with the settings file, before anything changes; going
     back to an older server is refused when a post-deployment migration it predates has run, unless a schema-skew
     check passed for the pair (--schema-skew-ok);
  2. the restore point (UTC) is printed and kept in the status, then pre-deployment migrations only;
  3. the new server starts beside the serving one; requests with the header Paperboat-Route: next reach it
     while it is healthy, and 5%, 25%, 50% of new clients, then all (--steps), each step a proxy reload holding
     2m (--hold): a step moves on only when the new server stayed ready and answered no request with a 5xx;
  4. at 100% the previous server drains and stops; only then the post-deployment migrations run.
A red step sends every request back to the previous server, stops the new one and restores the files.
--force skips the steps; --abort stops a running upgrade. A server build that is not a signed release is rolled out
the same way by pbh apply --server-image REF. PAPERBOAT_UPGRADE_HOLD and PAPERBOAT_UPGRADE_STEPS in the settings file set the defaults.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh update [flags]
```

### Examples

```
  pbh update --to 2026.12.20.0
  pbh update --hold 10m
```

### Options

```
      --abort              server installations: stop the running upgrade; every request goes back to the serving server
      --force              upgrade without traffic steps: the new server takes every request as soon as it is ready
  -h, --help               help for update
      --hold string        how long each traffic step of an upgrade lasts before the next (default 2m0s; PAPERBOAT_UPGRADE_HOLD)
      --schema-skew-ok     a schema-skew check passed for going back to this older server on the database's newer schema
      --short-stop         stop the server before the new one starts, on a machine without room for two; the old one comes back if the new one fails
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
      --steps string       the traffic steps of an upgrade, percent of new clients, such as 5,25,50; 100% always follows (default 5,25,50; PAPERBOAT_UPGRADE_STEPS)
      --to string          the signed release VERSION to update to (default: the newest on a server's machine, the server's own version on a node; an older one goes back)
      --yes                update without asking
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

