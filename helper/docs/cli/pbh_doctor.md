## pbh doctor

Check that the parts here run and that tunnel ports are reachable

### Synopsis

Check that each part on this machine runs (server|console|admin|proxy|storage|tracker|relay|edge|database), and on a machine
with a tunnel edge or relay that it can serve public tunnel ports: the outgoing port range, the host firewall for
the ports this node listens on (carrier, relay, claim, TCP and UDP 443) and the public port range, per-address connection limits, and a reachability test of a
test port from the control plane. Each failed check names the fix. Installations without a tunnel
need no host setup and report so. Fails when nothing is installed in --state-dir.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh doctor [flags]
```

### Examples

```
  pbh doctor
```

### Options

```
  -h, --help               help for doctor
      --state-dir string   installation state directory (default "/var/lib/paperboat-selfhost")
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

