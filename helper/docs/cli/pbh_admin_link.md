## pbh admin link

Print a one-time link into the admin panel, for the first or a locked-out admin

### Synopsis

Print a one-time link into the admin panel: for the first admin while there is none, otherwise for an admin who is
locked out. It works once, for one hour. With the error tracker on this machine it also prints the link to choose a password there,
which works once, for three days. Run it on the machine of the server; where only the error tracker runs, it prints that link alone. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh admin link [flags]
```

### Options

```
      --email string          the admin's address, such as you@example.test (default: PAPERBOAT_OPERATOR_EMAIL)
  -h, --help                  help for link
      --reset-second-factor   also remove the admin's second factor; they set up a new one
      --state-dir string      installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh admin](pbh_admin.md)	 - Print an admin panel link or a machine install command

