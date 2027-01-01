## pb daemon restart

Restart Paperboat's connection and terminals host on this machine

### Synopsis

Restart Paperboat's host on this machine: the Paperboat service stops and starts the process that runs connections, exec, files and tunnels as this computer's login user. Terminals survive the restart. The service itself keeps running; inspect pb daemon status afterward.

start, stop, restart and status act on this computer's one Paperboat service, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb daemon restart [flags]
```

### Options

```
  -h, --help   help for restart
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string   configuration file
      --server string   Paperboat server URL
```

### SEE ALSO

* [pb daemon](pb_daemon.md)	 - Take this machine online or offline and show Paperboat's state

