## pbh admin

Print an admin panel link or a machine install command

### Synopsis

Print a one-time link into the admin panel (pbh admin link), for the first admin or one who is
locked out, or print the install command that adds another machine (pbh admin machine). Both
work once and expire after an hour, and both need root on the server's machine.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh admin [flags]
```

### Options

```
  -h, --help   help for admin
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host
* [pbh admin link](pbh_admin_link.md)	 - Print a one-time link into the admin panel, for the first or a locked-out admin
* [pbh admin machine](pbh_admin_machine.md)	 - Print the install command for the machine of the console, admin panel or watcher

