## pb team bucket get

Show the team's bucket

### Synopsis

Show the team's bucket: its endpoint, region, bucket name, folder prefix, access key ID and when Paperboat last wrote, read and deleted a check object in it. The secret access key is stored encrypted and is never shown, by this command or anywhere else.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team bucket get <team> [flags]
```

### Examples

```
  pb team bucket get acme
```

### Options

```
  -h, --help   help for get
      --json   print JSON
```

### SEE ALSO

* [pb team bucket](pb_team_bucket.md)	 - The team's own S3-compatible bucket (owners and admins)

