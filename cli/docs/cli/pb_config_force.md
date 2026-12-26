## pb config force

Force a scoped configuration direction

### Synopsis

Force one pull or push direction for the named machine, optionally limited to a path. This bypasses the normal conflict choice for that scope; the confirmation names the direction.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config force <pull|push> <machine> [path] [flags]
```

### Examples

```
  pb config force pull homelab
  pb config force push homelab .zshrc --yes
```

### Options

```
  -h, --help   help for force
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

