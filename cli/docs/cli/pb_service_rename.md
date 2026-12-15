## pb service rename

Rename a published service

### Synopsis

Give a published service a new name. <service> is <name>.<machine> or its id. The
old address stops working at once and the new one takes its place; who may reach the
service does not change.

JSON output is supported with --json.

```
pb service rename <service> <new-name> [flags]
```

### Examples

```
  pb service rename nas.homelab files
```

### Options

```
  -h, --help   help for rename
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

