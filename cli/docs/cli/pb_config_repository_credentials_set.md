## pb config repository credentials set

Read a credential profile from a private JSON file or stdin

### Synopsis

Resolve a custom Git repository by ID or name and read its authentication profile from --file. Use --file - for stdin. The profile is validated and stored privately on this machine for repository access.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config repository credentials set <repository> [flags]
```

### Examples

```
  pb config repository credentials set dotfiles --file credentials.json
```

### Options

```
      --file string   private profile file; use - for stdin
  -h, --help          help for set
      --json          print JSON
```

### SEE ALSO

* [pb config repository credentials](pb_config_repository_credentials.md)	 - Store credentials privately on this machine

