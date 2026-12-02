## pb daemon start

Start the Paperboat daemon in the background (a container without an init) and return once it has the recipe ENV

### Synopsis

Starts pb daemon --foreground detached and returns once it runs and, on a machine paired from a recipe, has loaded the recipe's ENV. In a container: pb daemon start && pb env run -- npm start. Does nothing when the daemon already runs. Linux containers only.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb daemon start [flags]
```

### Options

```
  -h, --help   help for start
```

### Options inherited from parent commands

```
      --config string      configuration file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      Paperboat server URL
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb daemon](pb_daemon.md)	 - Paperboat endpoint daemon

