## pb service restart

Restart Paperboat's connection and terminals host on this machine

### Synopsis

Restart Paperboat's connection and terminals host on this machine

Restart Paperboat's host on this machine: the Paperboat service stops and starts the process that runs connections, exec, files and tunnels as this computer's login user. Terminals survive the restart. The service itself keeps running; inspect pb service status afterward.

Service commands take this machine online or offline and show the state of the one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. Use status to inspect it and restart after a local configuration change.

JSON output is supported with --json.

```
pb service restart [flags]
```

### Options

```
  -h, --help   help for restart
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

