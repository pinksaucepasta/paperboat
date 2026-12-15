## pb service unpublish

Remove a published service

### Synopsis

Remove a published service. <service> is <name>.<machine> or its id. Its address
stops working for everyone at once; the port, host or network itself is not touched,
and you can publish it again.

JSON output is supported with --json.

```
pb service unpublish <service> [flags]
```

### Examples

```
  pb service unpublish nas.homelab
```

### Options

```
  -h, --help   help for unpublish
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

