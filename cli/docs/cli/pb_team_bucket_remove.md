## pb team bucket remove

Disconnect the team's bucket

### Synopsis

Disconnect the team's bucket. Paperboat forgets the stored access key and stops giving machines and browsers links to it. What the bucket already holds stays there for the team to manage, and terminal recordings stay on their machines, where they can still be replayed while the machine is online.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team bucket remove <team> [flags]
```

### Examples

```
  pb team bucket remove acme
```

### Options

```
  -h, --help   help for remove
      --json   print JSON
```

### SEE ALSO

* [pb team bucket](pb_team_bucket.md)	 - The team's own S3-compatible bucket (owners and admins)

