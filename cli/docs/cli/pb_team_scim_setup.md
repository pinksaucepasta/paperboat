## pb team scim setup

Open the WorkOS Admin Portal to connect your directory

### Synopsis

Print, and open in a browser where possible, a short-lived WorkOS Admin Portal link to connect your company directory with SCIM. Your IT admin follows the guide for your directory there. Once connected, Paperboat provisions members within seconds; map groups to roles with pb team scim map. The team needs enough seats.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team scim setup <team> [flags]
```

### Examples

```
  pb team scim setup acme
```

### Options

```
  -h, --help   help for setup
```

### SEE ALSO

* [pb team scim](pb_team_scim.md)	 - Directory sync (SCIM) for a team (owners and admins)

