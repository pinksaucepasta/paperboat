## pb team bucket set

Connect or change the team's bucket

### Synopsis

Save the bucket after Paperboat writes, reads back and deletes a small check object in it; a failing step is named and nothing is saved. Give the secret access key on standard input (--secret-access-key-stdin), never as an argument; leave it out to keep the stored key while the endpoint stays the same. For browser replay, the bucket's CORS settings must allow GET from the console's address.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team bucket set <team> [flags]
```

### Examples

```
  pb team bucket set acme --endpoint https://s3.example.com --region eu-1 --bucket acme-files --access-key-id KEYID
```

### Options

```
      --access-key-id string      access key ID
      --bucket string             bucket name
      --endpoint string           https address of the S3 service, without a path
  -h, --help                      help for set
      --json                      print JSON
      --path-style                address the bucket in the URL path (MinIO and some other services)
      --prefix string             optional folder inside the bucket
      --region string             region of the bucket
      --secret-access-key-stdin   read the secret access key from standard input
```

### SEE ALSO

* [pb team bucket](pb_team_bucket.md)	 - The team's own S3-compatible bucket (owners and admins)

