## pb team activity

Search the team audit log (owners, admins, auditors)

### Synopsis

Search the team audit log, newest first. Owners, admins and auditors can read it. Filter by actor (account ID, email or API token), action or action prefix, target, result (success or denied) and time range, or search text. Each event shows when, who, what, the result and the target. Use --json for the documented event shape and the next page cursor.

Events are kept for 30 days on the Free plan, 90 days on Pro and a year on Team, and as long as its admin sets on a self-hosted server; export them with pb team activity export.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team activity <team> [flags]
```

### Examples

```
  pb team activity acme --limit 20
  pb team activity acme --action billing --since 7d
  pb team activity acme --result denied --json
```

### Options

```
      --action string   action, or a prefix such as team or billing
      --actor string    account ID, email or API token ID
      --cursor string   next_cursor from the previous page
  -h, --help            help for activity
      --json            print the events as JSON, with next_cursor
      --limit int       maximum events, from 1 to 200 (default 50)
      --result string   success or denied
      --search string   text in the action, target name or actor email
      --since string    start: RFC 3339 time or a duration ago such as 24h or 7d
      --target string   target resource or machine ID
      --until string    end: RFC 3339 time or a duration ago
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions
* [pb team activity export](pb_team_activity_export.md)	 - Export the team audit log as CSV or JSON lines

