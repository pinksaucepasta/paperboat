## pb team invite

Invite a member by email, including before signup

### Synopsis

Invite a person by email address. They do not need an account yet: they sign in, verify
that email address, then accept the invitation. The invitation is for the member role and
expires; change the role afterwards with pb team role.

The team needs a spare seat, otherwise the invitation is refused and you must add seats first.

On a server without plans there are no seats, so an invitation is not refused for one.
The change applies to the team as it is now. A script that must not act on a team it has not
seen can pass --generation with the number from pb team get: any other generation is refused.

JSON output is supported with --json.

```
pb team invite <team> <email> [flags]
```

### Examples

```
  pb team get acme
  pb team invite acme ana@example.test
```

### Options

```
      --generation uint   refuse the change unless this is the team's current generation (default: the current one)
  -h, --help              help for invite
      --json              print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

