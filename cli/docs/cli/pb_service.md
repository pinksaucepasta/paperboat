## pb service

Manage the Paperboat background daemon service

### Synopsis

Manage the Paperboat background daemon service

Install, start, stop, restart, inspect, or uninstall the daemon system service. The service runs pb daemon as the operator account recorded at install and is separate from the privileged machine guard.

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
* [pb service install](pb_service_install.md)	 - Install the Paperboat daemon system service (runs as the operator account)
* [pb service restart](pb_service_restart.md)	 - Restart the Paperboat daemon system service
* [pb service start](pb_service_start.md)	 - Start Paperboat on this machine (undoes pb service stop)
* [pb service status](pb_service_status.md)	 - Show whether Paperboat's background and host services are running
* [pb service stop](pb_service_stop.md)	 - Stop Paperboat on this machine; it goes offline until pb service start
* [pb service uninstall](pb_service_uninstall.md)	 - Uninstall the Paperboat daemon system service

