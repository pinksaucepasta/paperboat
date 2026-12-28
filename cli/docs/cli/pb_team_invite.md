## pb team invite

Invite a member by email, including before signup

### Synopsis

Invite a person by email address. They do not need an account yet: they sign in, verify
that email address, then accept the invitation. The invitation is for the member role and
expires; change the role afterwards with pb team role.

The team needs a spare seat, otherwise the invitation is refused and you must add seats first.

On a server without plans there are no seats, so an invitation is not refused for one.
Pass --generation with the number from pb team get to refuse the change if the team has
changed since.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions

