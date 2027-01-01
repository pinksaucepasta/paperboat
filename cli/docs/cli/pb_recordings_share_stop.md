## pb recordings share stop

Stop sharing a recording

### Synopsis

Stop sharing a recording. Its link stops opening at once, also for whoever is loading it now;
sharing it again makes a new link. The recording itself stays, and people who already watched it
may have kept a copy.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb recordings share](pb_recordings_share.md)	 - Share a recording by link, or show and change its link

