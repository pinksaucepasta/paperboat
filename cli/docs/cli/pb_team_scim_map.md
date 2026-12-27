## pb team scim map

Map a directory group to a team role

### Synopsis

Map a directory group, by name or ID, to a team role: admin, billing, auditor or member, or none to remove the mapping. Someone in several mapped groups gets the highest role. With --mapped-only, only members of mapped groups are provisioned and everyone else is removed. Members managed by the directory change only through it.

Global options () apply to this command too; see pb(1).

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
      --mapped-only   provision only members of mapped groups
```

### SEE ALSO

* [pb team scim](pb_team_scim.md)	 - Directory sync (SCIM) for a team (owners and admins)

