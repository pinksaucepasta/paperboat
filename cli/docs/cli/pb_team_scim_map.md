## pb team scim map

Map a group of your company to a team role

### Synopsis

Map a group of your company, by name or ID, to a team role: admin, billing, auditor or member, or none to remove the mapping. Someone in several mapped groups gets the highest role. With --mapped-only, only people in mapped groups join, and everyone else your provider manages is removed. The role of these members changes only through the groups.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team scim map <team> <group> <admin|billing|auditor|member|none> [flags]
```

### Examples

```
  pb team scim map acme Engineering member
```

### Options

```
  -h, --help          help for map
      --json          print JSON
      --mapped-only   only people in mapped groups join
```

### SEE ALSO

* [pb team scim](pb_team_scim.md)	 - People and groups from your company (SCIM) for a team (owners and admins)

