## pb update

Update pb from the signed Paperboat release

### Synopsis

Update pb from the signed Paperboat release

Ask the Paperboat service to find, verify and install the signed Paperboat release now; it confirms the new version is healthy and rolls back if not. pb update status shows the installed version, the last update and the schedule; pb update settings changes the schedule. --from PATH installs a pb build from a local file (never a URL) and needs an administrator. On Linux and macOS the file is trusted only because root owns it and no other account can write it; no publisher signature is checked there. Windows also checks the file's signature. With --from, --force also installs a build that is not newer or, on Windows, not signed.

JSON output is supported with --json.

```
pb update [flags]
```

### Options

```
      --approve string   install the exact downloaded candidate ID after reviewing it
      --force            install now, allowing interruption of work that cannot be preserved; with --from, also a build that is not newer or, on Windows, not signed
      --from string      install a pb build from a local file (needs an administrator; Linux/macOS trust it by root ownership, Windows also checks its signature)
  -h, --help             help for update
      --json             print JSON
  -y, --yes              install without asking
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal
* [pb update bundle](pb_update_bundle.md)	 - Save an official update and its signed proof for offline installation
* [pb update check](pb_update_check.md)	 - Check the signed Paperboat release without installing it
* [pb update download](pb_update_download.md)	 - Download and verify an update without installing it
* [pb update settings](pb_update_settings.md)	 - View or change automatic update settings
* [pb update status](pb_update_status.md)	 - Show installed Paperboat update state

