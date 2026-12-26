## pbh serve

Run the node in the foreground (the systemd unit runs this)

### Synopsis

Run the installed node in the foreground: reapply the host firewall rules, serve the claim API on
the address chosen at install, and supervise the relay and edge containers until SIGINT or
SIGTERM. The paperboat-selfhost systemd unit runs this; run it by hand only to debug.

```
pbh serve [flags]
```

### Options

```
  -h, --help               help for serve
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

