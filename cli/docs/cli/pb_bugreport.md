## pb bugreport

Upload a redacted diagnostic bundle and print its support reference

### Synopsis

Collect a bounded, redacted diagnostic bundle for support. The bundle holds a manifest,
recent events, redacted events and status. Like tailscale bugreport, plain pb bugreport uploads it
and prints the support reference to give us, with the categories and bytes it sent. --record
starts recording, you reproduce the issue and press Enter, then it uploads; while recording, this
computer traces every operation, tagged with the reference. --local keeps the bundle on this
computer only: nothing is sent or traced, and the command prints where the bundle is.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

