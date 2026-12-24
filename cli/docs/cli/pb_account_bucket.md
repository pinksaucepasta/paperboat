## pb account bucket

Your own S3-compatible bucket (servers without plans)

### Synopsis

On a self-hosted server without plans, recordings and files waiting for your offline machines are kept on the server's own storage. Connect your own S3-compatible bucket to keep your personal workspace's there instead. Paperboat stores the access key encrypted and only signs short-lived links; everything in the bucket is encrypted before it leaves the machine, and the bucket's own security is yours. To play a recording in the browser, the bucket's CORS settings must allow GET from the console's address.

With --json, this command group lists its available commands.

```
pb account bucket [flags]
```

### Options

```
  -h, --help   help for bucket
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb account](pb_account.md)	 - Manage your Paperboat account
* [pb account bucket get](pb_account_bucket_get.md)	 - Show your bucket and its uses
* [pb account bucket remove](pb_account_bucket_remove.md)	 - Disconnect your bucket
* [pb account bucket set](pb_account_bucket_set.md)	 - Connect or change your bucket

