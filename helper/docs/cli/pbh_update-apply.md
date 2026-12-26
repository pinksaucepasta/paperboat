## pbh update-apply

Run the update an Update button asked for (the service starts this)

### Synopsis

Run the update the console or the admin panel requested for this node, reporting each step to it. The service starts this in
its own systemd unit; run pbh update to update by hand.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh update-apply [flags]
```

### Examples

```
  pbh update-apply --request REQUEST --to VERSION
```

### Options

```
  -h, --help               help for update-apply
      --request string     update request id
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
      --to string          release version
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

