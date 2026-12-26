## pb update status

Show installed Paperboat update state

### Synopsis

Show installed Paperboat update state

Show the installed release and updater state, including any pending or failed transition. This reads local update state rather than downloading and installing a new release.

Updates use signed release metadata and preserve artifact authenticity and rollback protection. Check asks your server which version it runs; status reports the installed updater state. A failed update should leave the known installation usable and report a recovery action.

```
pb update status [flags]
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb update](pb_update.md)	 - Update pb to the version your server runs

