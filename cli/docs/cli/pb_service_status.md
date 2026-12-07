## pb service status

Show whether Paperboat's background and host services are running

### Synopsis

Show whether Paperboat's background and host services are running

Report whether the daemon system service is installed and running, or "offline (stopped by owner)" after pb service stop. Runtime readiness and account connectivity may require pb status or pb doctor as well.

Service commands manage this machine's background Paperboat daemon through the host operating system. It is a system service that runs pb daemon as the operator account recorded at install; it is not a separate Paperboat binary. Use status to inspect the supervised process and restart after a local configuration change.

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

* [pb service](pb_service.md)	 - Manage the Paperboat background daemon service

