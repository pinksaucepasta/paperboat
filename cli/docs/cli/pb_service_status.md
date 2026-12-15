## pb service status

Show whether Paperboat is running and online on this machine

### Synopsis

Show whether Paperboat is running and online on this machine

Ask the Paperboat service whether it runs, whether this machine is online or "offline (stopped by owner)" after pb service stop, whether its host is ready, and which account uses Paperboat here. Any local account may ask; pb status and pb doctor say more about connectivity.

Service commands take this machine online or offline and show the state of the one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. Use status to inspect it and restart after a local configuration change.

JSON output is supported with --json.

```
pb service status [flags]
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Publish Services, or take this machine online or offline and show the Paperboat service's state

