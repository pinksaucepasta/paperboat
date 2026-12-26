## pb tunnel key delete

Delete an access key, by name or ID

### Synopsis

Delete an access key of this tunnel, by its name or ID, after asking. Within 10 seconds,
requests and WebSockets that use the key end and new ones are refused.

```
pb tunnel key delete <tunnel> <key> [flags]
```

### Examples

```
  pb tunnel key delete web "deploy hook"
```

### Options

```
  -h, --help   help for delete
      --json   print JSON
  -y, --yes    delete without asking
```

### SEE ALSO

* [pb tunnel key](pb_tunnel_key.md)	 - Manage access keys, for scripts and webhooks that can't sign in

