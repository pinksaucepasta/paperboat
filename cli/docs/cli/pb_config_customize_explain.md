## pb config customize explain

Show command expansion without executing it

### Synopsis

Expand the supplied command arguments using the current local shortcuts and defaults without running the result. Place arguments after -- so they are interpreted as the proposed command.

Customization is local to this CLI installation. It can change shortcuts, command defaults, and terminal appearance without changing account credentials or remote resources. Validate or explain preferences before applying an unfamiliar document.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config customize explain -- <arguments...> [flags]
```

### Examples

```
  pb config customize explain -- connect homelab
```

### Options

```
  -h, --help   help for explain
      --json   print machine-readable JSON
```

### SEE ALSO

* [pb config customize](pb_config_customize.md)	 - Import, check or reset local shortcuts, command defaults and appearance

