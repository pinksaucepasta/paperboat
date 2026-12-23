## pb session attach

Choose and attach to a durable terminal session

### Synopsis

Choose and attach to a durable terminal session

Choose a durable session for an environment and attach the local terminal. If several sessions exist, select the exact one; status-bar options affect only this terminal presentation. --record records the terminal from here on; one that has ended starts again, recorded from its first output.

Terminal sessions persist independently of a single connection and can be reattached after a disconnect. Sharing grants explicit access to a named session. Closing, deleting, and removing a participant have different effects; inspect the selected session before acting.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb session attach [environment] [session] [flags]
```

### Options

```
      --debug                          show the pb versions used by this terminal session
  -h, --help                           help for attach
      --record                         record this terminal, or do not open it
      --status-bar string              status bar for this attach: auto, on, or off
      --status-bar-fullscreen string   status bar in full-screen applications: hide or show
      --status-bar-theme string        status bar theme: terminal, dark, light, or mono
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

