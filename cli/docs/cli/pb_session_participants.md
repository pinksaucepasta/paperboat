## pb session participants

Show terminal sharing and connected participants

### Synopsis

Show terminal sharing and connected participants

Show current participants and sharing grants for one session. Use this to review access before removing a teammate or ending sharing.

Terminal sessions persist independently of a single connection and can be reattached after a disconnect. Sharing grants explicit access to a named session. Closing, deleting, and removing a participant have different effects; inspect the selected session before acting.

JSON output is supported with --json.

```
pb session participants <session-id> [flags]
```

### Examples

```
  pb session participants session_abc123
```

### Options

```
  -h, --help   help for participants
      --json   print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

