## pb update check

Check which version your server runs, without installing it

### Synopsis

Ask your server which version of pb it runs and check it in the signed release metadata, without installing it. The result can report availability and trust errors separately from installed state.

Updates use signed release metadata and preserve artifact authenticity and rollback protection. Check asks your server which version it runs; status reports the installed updater state. A failed update should leave the known installation usable and report a recovery action.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb update check [flags]
```

### Options

```
  -h, --help   help for check
      --json   print JSON
```

### SEE ALSO

* [pb update](pb_update.md)	 - Update pb to the version your server runs

