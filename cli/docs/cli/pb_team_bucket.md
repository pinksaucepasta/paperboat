## pb team bucket

The team's own S3-compatible bucket (owners and admins)

### Synopsis

A team connects its own S3-compatible bucket. It holds the recordings of closed terminals, so they replay when their machine is offline, and files sent to a teammate's offline machine, for up to 30 days. Paperboat stores the access key encrypted and only signs short-lived links; everything in the bucket is encrypted before it leaves the machine, and the bucket's own security is the team's. To play a recording in the browser, the bucket's CORS settings must allow GET from the console's address.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team bucket [flags]
```

### Options

```
  -h, --help   help for bucket
```

### SEE ALSO

* [pb team](pb_team.md)	 - Manage teams, members and permissions
* [pb team bucket get](pb_team_bucket_get.md)	 - Show the team's bucket
* [pb team bucket remove](pb_team_bucket_remove.md)	 - Disconnect the team's bucket
* [pb team bucket set](pb_team_bucket_set.md)	 - Connect or change the team's bucket

