## pb update

Update pb to the version your server runs

### Synopsis

Update pb to the version your server runs

Go up to the version of pb your server runs, now. The files are the signed Paperboat release, never the server's own. The Paperboat service confirms the new version is healthy and rolls back if not. pb update status shows the installed version, the last update and the schedule; pb update settings changes the schedule. pb never goes to an older version by itself: --to-server-version does it after a question (--yes skips it), only between versions that keep their data in the same format. --from PATH installs from a local file (never a URL) and needs an administrator; root must own the file and no other account may write it. An official .pb-update bundle (pb update bundle) is verified by its signed release metadata, like a download, and a release its publisher paused or withdrew is refused. A plain pb build has no such proof: on Linux and macOS it is trusted only because of that ownership, and Windows also checks its signature. With --from, --force also installs a release or build that is not newer or, on Windows, an unsigned build; it never skips a bundle's signed checks.

JSON output is supported with --json.

```
pb update [flags]
```

### Options

```
      --force               with --from, also install a release or build that is not newer or, on Windows, an unsigned build (no effect without --from)
      --from string         install from a local file (needs an administrator): an official .pb-update bundle (verified by its signed proof), or a pb build (Linux/macOS trust it by root ownership, Windows also checks its signature)
  -h, --help                help for update
      --json                print JSON
      --to-server-version   go to the version your server runs, also when it is older than this one (asks first)
      --yes                 do not ask before ending open connections or going to an older version
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb update bundle](pb_update_bundle.md)	 - Save an official update and its signed proof for offline installation
* [pb update check](pb_update_check.md)	 - Check which version your server runs, without installing it
* [pb update settings](pb_update_settings.md)	 - View or change automatic update settings
* [pb update status](pb_update_status.md)	 - Show installed Paperboat update state

