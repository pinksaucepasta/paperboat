## pb env names access

Show or set whether commands on machines can list ENV names in this workspace

### Synopsis

Show, or with on|off set, "Commands on machines can list ENV names" for the active workspace (--workspace, default personal). It is on by default. Off, `pb env names` on the workspace's machines is refused; `pb env run` still gives commands their values, so this is a policy for the listing, not a lock. For a team only the owner or an admin may change it.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env names access [on|off] [flags]
```

### Examples

```
  pb env names access
  pb env names access off
  pb env names access on --workspace my-team
```

### Options

```
  -h, --help   help for access
      --json   print the setting as JSON
```

### SEE ALSO

* [pb env names](pb_env_names.md)	 - List the names of the ENV variables commands on this machine receive (never values)

