## pbh journal

Size the host journal that keeps the logs (install runs it too)

### Synopsis

Size the host journal that keeps the containers' logs, the way pbh install and update do: logs are capped by
size only (the oldest lines go first, with no age limit) and the journal never takes its disk below a free-space
floor. PAPERBOAT_LOG_MAX_SIZE (default 32G) sets the cap and PAPERBOAT_LOG_KEEP_FREE (default 10G, at most a
fifth of the disk) the floor, both in the settings file; a value set once is kept. Logs survive every container
recreate: read them with journalctl -t paperboat-edge (or -server, and so on). Named a container part
(server|console|admin|proxy|storage|tracker|relay|edge), it also prints that container's Docker logging as JSON; the
database is not accepted because it keeps its own log file. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh journal [part] [flags]
```

### Examples

```
  pbh journal edge
```

### Options

```
  -h, --help   help for journal
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

