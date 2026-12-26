## pb account bucket set

Connect or change your bucket

### Synopsis

Save your bucket after Paperboat writes, reads back and deletes a small check object in it; a failing step is named and nothing is saved. Give the secret access key on standard input (--secret-access-key-stdin), never as an argument; leave it out to keep the stored key while the endpoint stays the same.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb account bucket set [flags]
```

### Examples

```
  pb account bucket set --endpoint https://s3.example.com --region eu-1 --bucket my-files --access-key-id KEYID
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

* [pb account bucket](pb_account_bucket.md)	 - Your own S3-compatible bucket (servers without plans)

