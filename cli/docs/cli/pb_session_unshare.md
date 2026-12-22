## pb session unshare

End sharing while preserving the owner's terminal

### Synopsis

End sharing while preserving the owner's terminal

End sharing for one session while preserving the owner's terminal and history. Teammates lose the shared grant, and guests who joined with a code are disconnected, also after the code stopped letting new people join.

Terminal sessions persist independently of a single connection and can be reattached after a disconnect. Sharing grants explicit access to a named session. Closing, deleting, and removing a participant have different effects; inspect the selected session before acting.

JSON output is supported with --json.

```
pb session unshare <session-id> [flags]
```

### Examples

```
  pb session unshare session_abc123
```

### Options

```
  -h, --help   help for unshare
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

