## pb service

Take this machine online or offline, or show the Paperboat service's state

### Synopsis

Asks the Paperboat service (paperboatd) to take this machine online or offline, restart its host, or report its state. These are administrator commands: the computer's Paperboat user runs them directly, and an administrator runs them with sudo (or from an administrator terminal on Windows), as itself. Other accounts can only read the status.

Take this machine online (start) or offline (stop), restart Paperboat's host, or show the Paperboat service's state. The installer registers the one service; only an administrator stops or starts the service itself, with the operating system's service manager.

With --json, this command group lists its available commands.

```
pb service [flags]
```

### Options

```
  -h, --help   help for service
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

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal
* [pb service restart](pb_service_restart.md)	 - Restart Paperboat's connection and terminals host on this machine
* [pb service start](pb_service_start.md)	 - Bring this machine online (undoes pb service stop)
* [pb service status](pb_service_status.md)	 - Show whether Paperboat is running and online on this machine
* [pb service stop](pb_service_stop.md)	 - Take this machine offline until pb service start; the service keeps running

