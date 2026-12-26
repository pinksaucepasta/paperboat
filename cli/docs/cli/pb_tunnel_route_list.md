## pb tunnel route list

List tunnel routes

### Synopsis

List a tunnel's routes: ID, name, protocol, match, origin and state. Use the route ID
with route update, route remove, domain add and inspect. Page with --cursor and --limit.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel route list <tunnel> [flags]
```

### Examples

```
  pb tunnel route list web
  pb tunnel route list web --limit 50 --json
```

### Options

```
      --cursor string   continue a previous page
  -h, --help            help for list
      --json            print canonical JSON
      --limit int       maximum results (1-200) (default 100)
```

### SEE ALSO

* [pb tunnel route](pb_tunnel_route.md)	 - Manage tunnel routes

