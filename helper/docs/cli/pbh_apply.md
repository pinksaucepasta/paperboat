## pbh apply

Make this machine what /etc/paperboat/paperboat.env says (--check only checks)

### Synopsis

Make this machine what the settings file /etc/paperboat/paperboat.env says: the parts named in
PAPERBOAT_PARTS, with the settings of the server and of pbh in one file (PAPERBOAT_REGION_NAME, PAPERBOAT_REGION_ID and PAPERBOAT_NODE_ID set the first region and node ID; the IDs are fixed once created). KEY=VALUE lines with # comments, owner root,
mode 0600; a secret is NAME=value or NAME_FILE=<path>, and containers get only its path. A name nobody knows is
refused. The new server checks the file before anything changes; then it starts beside the serving one (see pbh update
--help). --server-image REF rolls out a server build that is not a signed release. --check says whether the settings are good and what would change, and changes nothing.
Needs root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh apply [flags]
```

### Examples

```
  pbh apply --check
  pbh apply
  pbh apply --server-image registry.example.com/paperboat/server@sha256:<digest> --hold 10m
```

### Options

```
      --admin-image string     admin panel container image (default: the one this pbh release lists)
      --check                  check the settings and say what would change, without changing anything
      --console-image string   console container image (default: the one this pbh release lists)
      --edge-image string      edge container image (default: the one this pbh release lists)
      --force                  upgrade without traffic steps: the new server takes every request as soon as it is ready
  -h, --help                   help for apply
      --hold string            how long each traffic step of an upgrade lasts before the next (default 2m0s; PAPERBOAT_UPGRADE_HOLD)
      --no-service             write the configuration without starting anything (isolated testing)
      --proxy-image string     Caddy container image (default: the one this pbh release lists)
      --relay-image string     relay container image (default: the one this pbh release lists)
      --restoring              only start the server and see that it is ready; pbh restore uses it before it goes on with a restored database
      --schema-skew-ok         a schema-skew check passed for going back to this older server on the database's newer schema
      --server-image string    server container image, NAME@sha256:DIGEST or a local image ID (default: the one this pbh release lists)
      --short-stop             stop the server before the new one starts, on a machine without room for two; the old one comes back if the new one fails
      --state-dir string       protected installation directory (default "/var/lib/paperboat-selfhost")
      --steps string           the traffic steps of an upgrade, percent of new clients, such as 5,25,50; 100% always follows (default 5,25,50; PAPERBOAT_UPGRADE_STEPS)
      --tls string             acme: Let's Encrypt certificates (default); internal: the proxy's own CA, for tests
      --unattended             nobody reads what this prints: show no key and no password (updates)
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

