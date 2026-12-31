## pb session attach

Choose and attach to a durable terminal session

### Synopsis

Choose a durable session on a machine and attach the local terminal. If several sessions exist, select the exact one; status-bar options affect only this terminal presentation. --record records the terminal from here on; one that has ended starts again, recorded from its first output.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session attach [machine] [session] [flags]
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

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

