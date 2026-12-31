## pbh admin machine

Print the install command for the machine of the console, admin panel or watcher

### Synopsis

Print the command that adds another machine for the console, the admin panel, the file storage or the watcher, as "Add server" in the
admin panel does: for when the admin panel itself goes there. It works once, for one hour. Run it on the machine of the server.
Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh admin machine <parts> [flags]
```

### Examples

```
  pbh admin machine console,admin
```

### Options

```
  -h, --help               help for machine
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh admin](pbh_admin.md)	 - Print an admin panel link or a machine install command

