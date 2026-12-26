## pbh status

Show the paperboat-selfhost service state

### Synopsis

Show the paperboat-selfhost service state (systemctl status). A running service does not mean
it is ready; run pbh doctor to check this host, and open Network in the console to check what it runs.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh status [flags]
```

### Examples

```
  pbh status
```

### Options

```
  -h, --help   help for status
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

