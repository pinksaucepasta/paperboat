## pb tunnel route

Manage tunnel routes

### Synopsis

List, add, update or remove the routes of a tunnel. A route ties a protocol, a match
(a hostname and an optional path prefix) and an origin together, and a tunnel can have several.
Each change may return an operation that is still connecting; see pb tunnel status.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel route [flags]
```

### Examples

```
  pb tunnel route list web
  pb tunnel route add web --name app --to http://127.0.0.1:8080 --domain app.example.com
```

### Options

```
  -h, --help   help for route
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made
* [pb tunnel route add](pb_tunnel_route_add.md)	 - Add a tunnel route
* [pb tunnel route list](pb_tunnel_route_list.md)	 - List tunnel routes
* [pb tunnel route remove](pb_tunnel_route_remove.md)	 - Remove a tunnel route
* [pb tunnel route update](pb_tunnel_route_update.md)	 - Update a tunnel route

