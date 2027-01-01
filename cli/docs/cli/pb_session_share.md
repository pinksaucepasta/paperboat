## pb session share

Grant a team or teammate viewer or interactive access

### Synopsis

Sharing includes up to 64 KiB of recent output, further bounded by attachment capacity, then live output. Recent output may reveal secrets regardless of ENV permissions. Interactive typing may interleave in host receive order and uses the shell's OS permissions.

Grant a named teammate or team viewer or interactive access to one exact session. --all selects the all-team audience; --role controls whether the recipient can type. Without --team, --member and --role change what somebody who already has access can do, also a guest who joined with a code (by the ID `pb session participants` shows). After somebody is lowered to viewer, the join code lets new guests only watch.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session share <session-id> [flags]
```

### Examples

```
  pb session share session_abc123 --team acme --member account_abc123 --role viewer
  pb session share session_abc123 --member account_abc123 --role interactive
```

### Options

```
      --all             share with all team members
  -h, --help            help for share
      --json            print canonical JSON
      --member string   account ID of a teammate, or an ID that pb session participants shows
      --role string     viewer or interactive (default "viewer")
      --team string     team ID; leave out to change the role of somebody who already has access
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

