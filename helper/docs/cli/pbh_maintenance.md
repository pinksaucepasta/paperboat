## pbh maintenance

Maintenance on, off or status: nothing works for users while it is on

### Synopsis

Switch maintenance on or off, or show it. While it is on nothing works for users, and the console, pb and tunnels say
why; it never ends by itself. When the database does not answer, on works for the server of this machine alone and says so. Run it on
the machine of the server. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh maintenance <on|off|status> [flags]
```

### Examples

```
  pbh maintenance on --text "We move to a new machine." --until 2h
  pbh maintenance off
```

### Options

```
  -h, --help               help for maintenance
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
      --text string        with on: what people read, at most 500 characters
      --until string       with on: when you expect it to be over, a duration such as 2h or a time such as 2026-05-01T18:00:00Z
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

