## pb daemon run

Run Paperboat daemon under service supervision

### Synopsis

Run Paperboat daemon under service supervision

Run the endpoint daemon in the foreground for service supervision. It remains active until stopped and uses the selected local configuration and server; use pb daemon start and stop for ordinary lifecycle control.

start, stop, restart and status act on this computer's one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb daemon run [flags]
```

### Options

```
  -h, --help   help for run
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

* [pb daemon](pb_daemon.md)	 - Take this machine online or offline and show Paperboat's state

