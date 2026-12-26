## pb inbox set

Set this machine's Inbox directory

### Synopsis

Set the directory received files are written to. Give a full path on this computer, written
the way this computer writes paths; ~ at the start means your home directory. A relative path is
refused. The directory is created if it does not exist and must be writable only by you.
Files already delivered stay where they are.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb inbox set <directory> [flags]
```

### Examples

```
  pb inbox set ~/Inbox
  pb inbox set /srv/incoming --json
```

### Options

```
  -h, --help   help for set
      --json   print JSON
```

### SEE ALSO

* [pb inbox](pb_inbox.md)	 - See files sent to you and answer requests

