## pb team machine grant

Set all-member or selected-member machine capabilities

### Synopsis

Set the complete capability list for one all-member or selected-member grant. Effective access is the union of both grants. Use --active=false to revoke this grant. Team roles alone do not grant machine use.

Set the complete machine capability list for one member or all members at the expected team generation. --active can withdraw a grant; omitted capabilities are not implied.

A personal machine can be shared with a team while ownership stays personal, or explicitly transferred to team ownership and back to the personal account that enrolled it. Sharing and capability grants are separate decisions. Removing a team-owned machine revokes its enrollment; unsharing a personal machine withdraws that team's access.

JSON output is supported with --json.

```
pb team machine grant <team> <machine-id> [flags]
```

### Examples

```
  pb team machine grant acme m_abc123 --all-members --capability terminal --capability exec
  pb team machine grant acme m_abc123 --member ana --capability terminal
  pb team machine grant acme m_abc123 --all-members --capability terminal --active=false
```

### Options

```
      --active               set false to revoke this grant (default true)
      --all-members          grant every current and future accepted team member
      --capability strings   exact capabilities: terminal,exec,managed_ssh,files,preview_manage,tunnel_manage,private_access
      --generation uint      refuse the change unless this is the team's current generation (default: the current one)
  -h, --help                 help for grant
      --json                 print canonical JSON
      --member string        grant only this member (email address or account ID)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb team machine](pb_team_machine.md)	 - Share machines and manage exact team access

