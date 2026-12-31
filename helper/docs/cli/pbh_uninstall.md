## pbh uninstall

Remove the service and containers

### Synopsis

Stop the service and remove its containers, host firewall rules and the pbh
executables. On a machine that runs the server it asks first, because uninstalling stops the server for everyone;
--yes answers without asking, and without a terminal --yes is required. To remove only the node, take node
out of PAPERBOAT_PARTS in /etc/paperboat/paperboat.env and run pbh apply. Protected identity,
credentials and configuration are kept for a reinstall unless --remove-data is given, which deletes them
permanently: it asks first on a terminal, and needs --yes without one. Remove the record too: in the console
(Network, its region, the node, Remove node) or, for a main server, in the admin panel (Servers, this
machine, Remove server). Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh uninstall [flags]
```

### Examples

```
  pbh uninstall
  pbh uninstall --remove-data --yes
```

### Options

```
  -h, --help          help for uninstall
      --remove-data   also delete protected identity, credentials and configuration
      --yes           without asking: delete the data (with --remove-data), and uninstall a server here
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

