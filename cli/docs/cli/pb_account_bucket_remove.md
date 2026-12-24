## pb account bucket remove

Disconnect your bucket

### Synopsis

Disconnect your own bucket. Paperboat forgets the stored access key; what the bucket already holds stays there. New recordings and waiting files then go to the server's storage, where the server has one.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb account bucket](pb_account_bucket.md)	 - Your own S3-compatible bucket (servers without plans)

