## pb new

Open a fresh terminal on this machine in the current directory

### Synopsis

Create and attach a fresh durable terminal on this enrolled machine in the current directory. Its runtime must be running and the selected workspace must authorize this machine. Use --name to name the new session; use pb session attach to reconnect later. --record records it from its first output, or opens nothing.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb new [flags]
```

### Examples

```
  pb new
  pb new --name demo
  pb new --record
```

### Options

```
      --debug                          show the pb versions used by this terminal session
  -h, --help                           help for new
      --name string                    name for the fresh terminal session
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

* [pb](pb.md)	 - Your machines, terminals, links and files

