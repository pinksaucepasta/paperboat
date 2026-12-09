## pb update

Update pb from the signed Paperboat release

### Synopsis

Update pb from the signed Paperboat release

Download and verify a signed Paperboat release and install it. In a terminal it asks first (default yes); --yes, --json and unattended runs install without asking. While an earlier update is still activating, it waits for it to finish. Check and status are read-only; download never restarts services. Updates preserve existing terminal sessions and established managed SSH connections, wait for finite operations to finish, and restart previews and tunnels. The first migration from an older runtime requires its work to stop. --force permits interrupting work that cannot be preserved; artifact verification and rollback protection still apply. --from installs a local or HTTPS executable, package, or authenticated offline bundle. Bare supplied builds are custom; bundles retain official provenance.

JSON output is supported with --json.

```
pb update [flags]
```

### Options

```
      --approve string   install the exact downloaded candidate ID after reviewing it
      --force            install now, allowing interruption of work that cannot be preserved
      --from string      install a release file from a local path (the Paperboat service verifies it; needs an administrator)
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

