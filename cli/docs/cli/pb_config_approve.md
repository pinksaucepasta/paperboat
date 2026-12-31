## pb config approve

Approve the currently reviewed pull revision

### Synopsis

Approve the pull revision currently under review for the selected machine. This applies the reviewed revision; it does not approve an unrelated later repository change.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config approve <machine> [flags]
```

### Examples

```
  pb config approve homelab
```

### Options

```
  -h, --help   help for approve
      --json   print JSON
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

