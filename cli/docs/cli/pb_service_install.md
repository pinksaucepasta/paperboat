## pb service install

Install the Paperboat daemon system service (runs as the operator account)

### Synopsis

Install the Paperboat daemon system service (runs as the operator account)

Install the Paperboat daemon system service, which runs as the operator account recorded at install. On Linux and macOS pb install writes it and this command checks that it is there. Installation does not enroll a new account by itself.

Service commands manage this machine's background Paperboat daemon through the host operating system. It is a system service that runs pb daemon as the operator account recorded at install; it is not a separate Paperboat binary. Use status to inspect the supervised process and restart after a local configuration change.

JSON output is supported with --json.

```
pb service install [flags]
```

### Options

```
      --config string   configuration file path
  -h, --help            help for install
      --json            print JSON
      --server string   Paperboat server URL
```

### Options inherited from parent commands

```
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb service](pb_service.md)	 - Manage the Paperboat background daemon service

