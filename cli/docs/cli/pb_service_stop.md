## pb service stop

Stop Paperboat on this machine; it goes offline until pb service start

### Synopsis

Stop Paperboat on this machine; it goes offline until pb service start

Stop Paperboat on this machine, like stopping tailscaled: the current-user daemon stops and the machine service stops serving, so the machine shows Offline and remote exec, terminal and SSH to it fail. It stays offline, across reboots too, until pb service start. Nothing is uninstalled; pb uninstall removes Paperboat. Only this machine's enrolled user (or root/an administrator) can stop or start it.

Service commands manage the current user's background Paperboat daemon through the host operating system. The service runs pb daemon; it is not a separate Paperboat binary. Use status to inspect the supervised process and restart after a local configuration change.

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

* [pb service](pb_service.md)	 - Manage the Paperboat background daemon service

