## pb config show

Print the effective config

### Synopsis

Show effective local configuration after defaults and file settings are applied. Lines that pb config set cannot change say where they are set. Credentials and ENV secret values are not included in this output.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config show [flags]
```

### Options

```
  -h, --help   help for show
      --json   print JSON
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync

