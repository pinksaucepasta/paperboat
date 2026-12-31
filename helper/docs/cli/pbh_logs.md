## pbh logs

Show the logs of the parts here, or of one (--follow, --since, --lines)

### Synopsis

Show the logs of the parts on this machine. Name one (server|console|admin|proxy|storage|tracker|relay|edge|database), or none
for all of them, each line marked with its part. --lines (default 200, at most 10000) bounds what is read and --since
(for example 10m) the containers' lines; the database's log is a file, so only --lines bounds it. --follow keeps
streaming until interrupted. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh logs [part] [flags]
```

### Examples

```
  pbh logs --since 1h server
  pbh logs --follow relay
```

### Options

```
      --follow             keep streaming new lines until interrupted
  -h, --help               help for logs
      --lines int          most recent lines to show per component (at most 10000) (default 200)
      --since duration     only lines newer than this, for example 10m or 2h
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

