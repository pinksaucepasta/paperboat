## pbh serve

Run the node in the foreground (the systemd unit runs this)

### Synopsis

Run the installed parts in the foreground (server or pages, node firewall, claim API, relay and
edge, machine reporting, proxy certificate renewal, and update polling) until SIGINT or SIGTERM.
The paperboat-selfhost systemd unit runs this; run it by hand only to debug.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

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

