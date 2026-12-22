## pb daemon status

Show whether Paperboat is running and online on this machine

### Synopsis

Show whether Paperboat is running and online on this machine

Ask the Paperboat service whether it runs, whether this machine is online or "offline (stopped by owner)" after pb daemon stop, whether its host is ready, and which account uses Paperboat here. Any local account may ask; pb status and pb doctor say more about connectivity.

start, stop, restart and status act on this computer's one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

JSON output is supported with --json.

```
pb daemon status [flags]
```

### Options

```
  -h, --help   help for status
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

