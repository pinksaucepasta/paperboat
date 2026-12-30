## pbh

Install and manage your own Paperboat on this host

### Synopsis

Installs and manages your own Paperboat on this host: this machine can run
your own Paperboat (the parts in /etc/paperboat/paperboat.env), be a node of
one, or hold its database.

Settings parts (PAPERBOAT_PARTS): database, storage, tracker, server, console, admin, node, watcher.
Log and restart parts: server, console, admin, proxy, storage, tracker, relay, edge, database (the database when pbh runs it).

Add --debug to any command to also print its structured diagnostic records.
pbh reports its own errors to Paperboat. Add --no-telemetry to a command to
send it none; setup, install and restore keep that as PAPERBOAT_TELEMETRY=off
in /etc/paperboat/paperboat.env. For the first admin, or an admin who is
locked out, `pbh admin link` prints a one-time link into the admin panel, and
`pbh admin machine` prints the install command that adds another machine.

Exit status is 0 on success, 1 on failure, 2 for wrong use, 3 when going back
to an older server is refused for schema skew, and 4 when an update failed
after the new server took every request (do not roll back).

```
pbh [flags]
```

### Examples

```
  pbh setup             ask what to set up here
  pbh apply --check     say whether the settings are good, changing nothing
  pbh doctor            check the parts on this machine
  pbh logs --follow relay
```

### Options

```
      --debug          also print structured diagnostic records
  -h, --help           help for pbh
      --no-telemetry   send no error reports to Paperboat
  -v, --version        version for pbh
```

### SEE ALSO

* [pbh admin](pbh_admin.md)	 - Print an admin panel link or a machine install command
* [pbh apply](pbh_apply.md)	 - Make this machine what /etc/paperboat/paperboat.env says (--check only checks)
* [pbh check-host](pbh_check-host.md)	 - Check that this operating system and architecture are supported
* [pbh completion](pbh_completion.md)	 - Generate the autocompletion script for the specified shell
* [pbh doctor](pbh_doctor.md)	 - Check that the parts here run and that tunnel ports are reachable
* [pbh install](pbh_install.md)	 - Add this machine with an install command, or upgrade the node that runs here
* [pbh journal](pbh_journal.md)	 - Size the host journal that keeps the logs (install runs it too)
* [pbh logs](pbh_logs.md)	 - Show the logs of the parts here, or of one (--follow, --since, --lines)
* [pbh maintenance](pbh_maintenance.md)	 - Maintenance on, off or status: nothing works for users while it is on
* [pbh restart](pbh_restart.md)	 - Restart the service, or only one part
* [pbh restore](pbh_restore.md)	 - Bring Paperboat back from a backup, or take it back in time (--to)
* [pbh serve](pbh_serve.md)	 - Run the node in the foreground (the systemd unit runs this)
* [pbh setup](pbh_setup.md)	 - Set this machine up, or open the home screen where Paperboat runs (also plain pbh)
* [pbh status](pbh_status.md)	 - Show the paperboat-selfhost service state
* [pbh uninstall](pbh_uninstall.md)	 - Remove the service and containers
* [pbh update](pbh_update.md)	 - Update pbh and what it runs here to the latest (or --to) signed release
* [pbh update-apply](pbh_update-apply.md)	 - Run the update an Update button asked for (the service starts this)
* [pbh version](pbh_version.md)	 - Print the pbh version

