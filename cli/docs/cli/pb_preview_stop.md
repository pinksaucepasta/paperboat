## pb preview stop

Stop a temporary tunnel

### Synopsis

Stop one temporary tunnel, selected by its ID or name: its address stops answering. Other
tunnels are not affected. The command prints the stopped tunnel, or with
--json the stopped resource. pb preview delete does the same.

JSON output is supported with --json.

```
pb preview stop <preview> [flags]
```

### Examples

```
  pb preview stop preview_abc123
  pb preview stop preview_abc123 --json
```

### Options

```
  -h, --help   help for stop
      --json   print the stopped tunnel as JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Share a local app with a tunnel that ends by itself

