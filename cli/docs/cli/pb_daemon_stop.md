## pb daemon stop

Take this machine offline until pb daemon start; the service keeps running

### Synopsis

Take this machine offline until pb daemon start; the service keeps running

Take this machine offline, like tailscale down: the Paperboat service stops its host, so the machine shows Offline and remote exec, terminal and SSH to it fail. It stays offline, across reboots too, until pb daemon start. The service keeps running and nothing is uninstalled; pb uninstall removes Paperboat. Only the login user or an administrator can stop or start it.

start, stop, restart and status act on this computer's one Paperboat service, paperboatd, which runs as root (LocalSystem on Windows) and starts Paperboat's host as the login user. pb daemon --foreground and pb daemon run are the processes themselves, for a container or service supervision.

JSON output is supported with --json.

```
pb daemon stop [flags]
```

### Options

```
  -h, --help   help for stop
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

