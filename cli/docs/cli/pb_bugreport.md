## pb bugreport

Upload a redacted diagnostic bundle and print its support reference

### Synopsis

Collect a bounded, redacted diagnostic bundle for support. The bundle holds a manifest,
recent events, redacted events and status. Plain pb bugreport uploads it
and prints the support reference, who to give it to, and the categories and bytes it sent. The
server deletes an uploaded bundle after 14 days. --record
starts recording, you reproduce the issue and press Enter, then it uploads; while recording, this
computer traces every operation, tagged with the reference. --local keeps the bundle on this
computer only: nothing is sent or traced, and the command prints where the bundle is.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb bugreport [flags]
```

### Examples

```
  pb bugreport
  pb bugreport --record
  pb bugreport --local
  pb bugreport --json
```

### Options

```
  -h, --help     help for bugreport
      --json     print JSON
      --local    keep the bundle on this computer: send nothing, trace nothing
      --record   record while you reproduce the issue, then upload (traces this computer meanwhile)
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

