## pbh restart

Restart the service, or only one part

### Synopsis

Restart the paperboat-selfhost service, or only one part when named (server|console|admin|proxy|storage|tracker|relay|edge|database);
restart waits until a named container runs. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh restart [part] [flags]
```

### Examples

```
  pbh restart
  pbh restart edge
```

### Options

```
  -h, --help               help for restart
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

