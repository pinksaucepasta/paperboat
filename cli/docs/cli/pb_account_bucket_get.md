## pb account bucket get

Show your bucket and its uses

### Synopsis

Show your own bucket: its endpoint, region, bucket name, folder prefix, access key ID and when Paperboat last checked it. The secret access key is never shown.

JSON output is supported with --json.

```
pb account bucket get [flags]
```

### Examples

```
  pb account bucket get
```

### Options

```
  -h, --help   help for get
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

