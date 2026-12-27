## pb daemon run

Run Paperboat daemon under service supervision

### Synopsis

Run the endpoint daemon in the foreground for service supervision. It remains active until stopped and uses the selected local configuration and server; use pb daemon start and stop for ordinary lifecycle control.

start, stop, restart and status act on this computer's one Paperboat service, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb daemon run [flags]
```

### Options

```
  -h, --help   help for run
```

### Options inherited from parent commands

```
      --config string   configuration file
      --server string   Paperboat server URL
```

### SEE ALSO

* [pb daemon](pb_daemon.md)	 - Take this machine online or offline and show Paperboat's state

