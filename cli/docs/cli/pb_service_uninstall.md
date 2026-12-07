## pb service uninstall

Uninstall the Paperboat daemon system service

### Synopsis

Uninstall the Paperboat daemon system service

Remove the daemon system service. This does not by itself revoke the account's machine enrollment or uninstall the privileged machine guard.

Service commands manage this machine's background Paperboat daemon through the host operating system. It is a system service that runs pb daemon as the operator account recorded at install; it is not a separate Paperboat binary. Use status to inspect the supervised process and restart after a local configuration change.

JSON output is supported with --json.

```
pb service uninstall [flags]
```

### Options

```
  -h, --help   help for uninstall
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

