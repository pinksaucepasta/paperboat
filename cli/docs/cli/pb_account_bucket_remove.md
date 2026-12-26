## pb account bucket remove

Disconnect your bucket

### Synopsis

Disconnect your own bucket. Paperboat forgets the stored access key; what the bucket already holds stays there. New recordings and waiting files then go to the server's storage, where the server has one.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb account bucket remove [flags]
```

### Examples

```
  pb account bucket remove
```

### Options

```
  -h, --help   help for remove
      --json   print JSON
```

### SEE ALSO

* [pb account bucket](pb_account_bucket.md)	 - Your own S3-compatible bucket (servers without plans)

