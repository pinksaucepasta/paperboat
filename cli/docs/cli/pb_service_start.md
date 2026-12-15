## pb service start

Bring this machine online (undoes pb service stop)

### Synopsis

Bring this machine online (undoes pb service stop)

Bring this machine back online and undo pb service stop: the Paperboat service starts its host again, so the machine shows Online and accepts remote exec, terminal and SSH. The service itself always runs; only an administrator stops it with the service manager.

Service commands take this machine online or offline and show the state of the one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. Use status to inspect it and restart after a local configuration change.

JSON output is supported with --json.

```
pb service start [flags]
```

### Options

```
  -h, --help   help for start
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

