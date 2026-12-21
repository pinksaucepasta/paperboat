## pb service stop

Take this machine offline until pb service start; the service keeps running

### Synopsis

Take this machine offline until pb service start; the service keeps running

Take this machine offline, like tailscale down: the Paperboat service stops its host, so the machine shows Offline and remote exec, terminal and SSH to it fail. It stays offline, across reboots too, until pb service start. The service keeps running and nothing is uninstalled; pb uninstall removes Paperboat. Only the login user or an administrator can stop or start it.

Service commands take this machine online or offline and show the state of the one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. Use status to inspect it and restart after a local configuration change.

JSON output is supported with --json.

```
pb service stop [flags]
```

### Options

```
  -h, --help   help for stop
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

