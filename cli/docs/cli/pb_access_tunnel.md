## pb access tunnel

Open private TCP access to a private tunnel route

### Synopsis

Open private TCP access to an existing private tunnel route, selected by tunnel or route ID.
The command opens a loopback listener on this computer, prints its address and keeps the access
alive with periodic heartbeats; the access is released when the command ends or stops
heartbeating.

--listen is an IP address with an optional port; the default 127.0.0.1:0 picks a free
loopback port. 0.0.0.0 or a LAN address opens it to your network (with a warning).

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb access tunnel <tunnel-or-route> [flags]
```

### Examples

```
  pb access tunnel myroute
  pb access tunnel tun_abc123 --listen 127.0.0.1:8080
```

### Options

```
  -h, --help            help for tunnel
      --json            print canonical JSON
      --listen string   IP address and port to listen on (default: loopback, a free port); 0.0.0.0 opens it to your network (default "127.0.0.1:0")
```

### SEE ALSO

* [pb access](pb_access.md)	 - Open a private link or machine port on this computer

