## pbh install

Add this machine with an install command, or upgrade the node that runs here

### Synopsis

Add this machine to Paperboat as a node, or upgrade the node that runs here. There is one way to add one: copy the install
command and run it on the machine. For your workspace it is in the console (Network, your region, Add node); for a
Paperboat of your own, in its admin panel (Regions, the region, Add node). The command carries --api and a join token that works once, for one
hour. The node gets its region and name from it, and what it runs is chosen where the command came from. Run the command again when it
was cut off. On a machine that has a node, pbh install upgrades it in place and keeps its data (pbh update does that with the
newest release). For a Paperboat of your own use pbh setup. Needs root (it re-runs itself with sudo) unless --no-service is given.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh install [flags]
```

### Examples

```
  pbh install --api https://api.example.test --join-file /root/join
```

### Options

```
      --api string             address of the Paperboat server that made the install command
      --claim-listen string    local claim HTTPS listen address; its host is also where the relay and edge listen ([::] is IPv4 and IPv6, 0.0.0.0 IPv4 only) (default "[::]:7277")
      --control-ca string      CA certificate file for a private control plane (default: public roots)
      --edge-image string      edge container image (default: this release's own)
      --endpoint-host string   this machine's public IP address (detected when omitted)
  -h, --help                   help for install
      --join-file string       file with the install command's join token; the installer writes it
      --no-service             initialize without systemd (isolated testing)
      --proxy-file string      file with this network's internet proxy, such as http://proxy.example.test:3128; the installer writes it (pbh install saves it in the settings file)
      --relay-image string     relay container image (default: this release's own)
      --remove-sentry-dsn      delete the stored DSN: errors go to the server the node is connected to again
      --sentry-dsn string      DSN URL of your GlitchTip project to report errors to (a rerun replaces it; without one the relay and the edge report to the server they are connected to)
      --state-dir string       protected installation directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

