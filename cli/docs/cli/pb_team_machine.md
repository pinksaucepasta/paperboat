## pb team machine

Share machines and manage exact team access

### Synopsis

Share a personal enrollment, or explicitly transfer it to a team and back. Each teammate uses their own PB account and starts separate terminal sessions. All remote work runs as the enrolled OS user, so it shares that user's OS file and process permissions. Tunnel management covers existing private/team tunnels; create tunnels locally on the target machine. Machine grants do not grant ENV administration, public publication, resharing, or attachment to another person's terminal.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team machine [flags]
```

### Examples

```
  pb team machine share acme m_abc123
  pb team machine grant acme m_abc123 --all-members --capability terminal
  pb team machine requests acme
```

### Options

```
  -h, --help   help for machine
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions
* [pb team machine approve](pb_team_machine_approve.md)	 - Accept a machine a member asked to add to the team
* [pb team machine decline](pb_team_machine_decline.md)	 - Decline a machine a member asked to add to the team
* [pb team machine grant](pb_team_machine_grant.md)	 - Set all-member or selected-member machine capabilities
* [pb team machine remove](pb_team_machine_remove.md)	 - Revoke a team-owned machine's enrollment
* [pb team machine requests](pb_team_machine_requests.md)	 - List machines waiting for a team owner or admin
* [pb team machine share](pb_team_machine_share.md)	 - Share your personal machine with a team (grants are separate)
* [pb team machine transfer-to-personal](pb_team_machine_transfer-to-personal.md)	 - Return a team-owned machine to the personal account that enrolled it
* [pb team machine transfer-to-team](pb_team_machine_transfer-to-team.md)	 - Transfer your machine's enrollment to team ownership
* [pb team machine unshare](pb_team_machine_unshare.md)	 - Withdraw the team's grants while retaining personal ownership

