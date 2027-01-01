## pb config repository list

List connected repositories

### Synopsis

List the connected repositories available to your signed-in account, including their stable IDs, display names, and providers. Commands and config sync files name a repository by its display name.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config repository list [flags]
```

### Options

```
      --all            show every item, up to 10000
  -h, --help           help for list
      --json           print JSON
      --limit int      show at most this many items (1-200) (default 50)
      --owner string   filter owner: mine, shared, or an authorized account ID
      --q string       filter by resource name or ID
      --state string   filter by resource state
```

### SEE ALSO

* [pb config repository](pb_config_repository.md)	 - Connect custom Git repositories and manage machine credentials

