## pb update check

Check which version your server runs, without installing it

### Synopsis

Check which version your server runs, without installing it

Ask your server which version of pb it runs and check it in the signed release metadata, without installing it. The result can report availability and trust errors separately from installed state.

Updates use signed release metadata and preserve artifact authenticity and rollback protection. Check asks your server which version it runs; status reports the installed updater state. A failed update should leave the known installation usable and report a recovery action.

JSON output is supported with --json.

```
pb update check [flags]
```

### Options

```
  -h, --help   help for check
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb update](pb_update.md)	 - Update pb to the version your server runs

