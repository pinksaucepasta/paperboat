## pbh restore

Bring Paperboat back from a backup, or take it back in time (--to)

### Synopsis

On a new machine: bring a Paperboat back from the backups pbh made, or from a database that somebody else runs and
restored. It asks where they are and for the recovery key, installs the version that made the backup, starts the server and
checks it before the restore counts; only then this machine takes over. Switch the old machine off first. Without questions:
--from names a file with the PAPERBOAT_BACKUP_TO_ settings of the place, or with PAPERBOAT_DATABASE_DSN.
On a machine that runs Paperboat, --to takes its database back in time. The present one comes back when the server does not
work with the earlier one, and is kept for a week otherwise. Files are not part of either. Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh restore [flags]
```

### Examples

```
  pbh restore
  pbh restore --to '2026-12-22 14:30'
```

### Options

```
      --from string                on a new machine, without questions: a file with the backup place's settings, or with PAPERBOAT_DATABASE_DSN
  -h, --help                       help for restore
      --recovery-key-file string   with --from: the file with the recovery key
      --tls string                 as in pbh apply
      --to string                  the moment to return to, in this machine's time, such as '2026-12-22 14:30'; latest is the newest state
      --undo                       return to what was here before a restore that was cut off
      --yes                        do not ask before the database is replaced
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

