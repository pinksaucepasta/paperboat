## pb recordings share stop

Stop sharing a recording

### Synopsis

Stop sharing a recording. Its link stops opening at once, also for whoever is loading it now;
sharing it again makes a new link. The recording itself stays, and people who already watched it
may have kept a copy.

JSON output is supported with --json.

```
pb recordings share stop <recording-id> [flags]
```

### Examples

```
  pb recordings share stop rec_abc123
```

### Options

```
  -h, --help   help for stop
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

* [pb recordings share](pb_recordings_share.md)	 - Share a recording by link, or show and change its link

