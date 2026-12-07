## pb service start

Start Paperboat on this machine (undoes pb service stop)

### Synopsis

Start Paperboat on this machine (undoes pb service stop)

Start Paperboat on this machine and undo pb service stop: the machine service serves again (the machine shows Online and accepts remote exec, terminal and SSH), then the daemon starts.

Service commands manage this machine's background Paperboat daemon through the host operating system. It is a system service that runs pb daemon as the operator account recorded at install; it is not a separate Paperboat binary. Use status to inspect the supervised process and restart after a local configuration change.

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

* [pb service](pb_service.md)	 - Manage the Paperboat background daemon service

