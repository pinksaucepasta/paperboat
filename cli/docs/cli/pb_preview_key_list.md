## pb preview key list

List access keys

### Synopsis

Lists the access keys of this preview: their name, ID, when they were made and when they were last
used. The keys themselves are never shown again; if one is lost, delete it and create another.

JSON output is supported with --json.

```
pb preview key list <preview> [flags]
```

### Examples

```
  pb preview key list preview_abc123
```

### Options

```
  -h, --help   help for list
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

* [pb preview key](pb_preview_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

