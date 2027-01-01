## pb config repository credentials remove

Remove this machine's saved repository credentials

### Synopsis

Find a custom Git repository by its name and remove this machine's saved authentication profile. The repository registration and its content remain available; configure another profile before operations that require private repository authentication.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config repository credentials remove <repository> [flags]
```

### Examples

```
  pb config repository credentials remove dotfiles
```

### Options

```
  -h, --help   help for remove
      --json   print JSON
```

### SEE ALSO

* [pb config repository credentials](pb_config_repository_credentials.md)	 - Store credentials privately on this machine

