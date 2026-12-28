## pb inbox

See files sent to you and answer requests

### Synopsis

Manage this machine's Paperboat Inbox, where files sent to it arrive. Three settings and one
queue live here: the local directory received files are written to (path, set, reset), the
account's rule for team file requests (policy), and the team file requests waiting for your
decision (requests, approve, decline). Files stay in the Inbox until you remove them. Sending
is pb send.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb inbox [flags]
```

### Examples

```
  pb inbox path
  pb inbox requests
  pb inbox policy automatic
```

### Options

```
  -h, --help   help for inbox
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb inbox approve](pb_inbox_approve.md)	 - Approve an exact team file request
* [pb inbox decline](pb_inbox_decline.md)	 - Decline an exact team file request
* [pb inbox path](pb_inbox_path.md)	 - Show this machine's Inbox directory
* [pb inbox policy](pb_inbox_policy.md)	 - Show or update team file acceptance
* [pb inbox requests](pb_inbox_requests.md)	 - List team file requests
* [pb inbox reset](pb_inbox_reset.md)	 - Restore the default Inbox directory
* [pb inbox set](pb_inbox_set.md)	 - Set this machine's Inbox directory

