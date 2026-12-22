## pb daemon start

Bring this machine online: start Paperboat in the background (undoes pb daemon stop)

### Synopsis

Bring this machine online: start Paperboat in the background (undoes pb daemon stop)

Bring this machine online and undo pb daemon stop: Paperboat starts its host, so the machine shows Online and accepts remote exec, terminal and SSH. It returns once the host is ready and, on a machine paired from a recipe, the recipe's ENV is loaded. Where Paperboat is installed as a service (systemd, launchd, the Windows service) it also starts that service when it is stopped; in a container without an init it starts pb daemon --foreground detached, for example pb daemon start && pb env run -- npm start. Does nothing when Paperboat already runs.

start, stop, restart and status act on this computer's one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

JSON output is supported with --json.

```
pb daemon start [flags]
```

### Options

```
  -h, --help   help for start
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      configuration file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      Paperboat server URL
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb daemon](pb_daemon.md)	 - Take this machine online or offline and show Paperboat's state

