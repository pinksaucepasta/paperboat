## pb preview delete

Delete a temporary tunnel

### Synopsis

Delete a temporary tunnel

End the selected temporary tunnel: its address stops answering. This command currently performs the same stop operation as pb preview stop; use status first if you need its current state.

JSON output is supported with --json.

```
pb preview delete <preview> [flags]
```

### Examples

```
  pb preview delete preview_abc123
```

### Options

```
  -h, --help   help for delete
      --json   print the deleted tunnel as JSON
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

