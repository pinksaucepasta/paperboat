## pb domain add

Add a domain and show its DNS records

### Synopsis

Add a domain you control to the active workspace and print the DNS records to create at your
DNS provider: a CNAME that proves you control it, and the records that point names at
Paperboat. Then run pb domain verify. Once the domain is verified, any name one level under it
works with --domain on tunnels.

With --for private the domain names your machines: homelab.home.example.com, 3000.homelab.home.example.com
and the services on them open on every computer and phone of the workspace, and nowhere else. A workspace has
one such domain, and nothing has to be set up on the computers.

JSON output is supported with --json.

```
pb domain add <domain> [flags]
```

### Examples

```
  pb domain add dev.example.com
  pb domain add home.example.com --for private
  pb domain add dev.example.com --json
```

### Options

```
      --for string   what the domain is for: tunnels (public) or private (your machines, only on your computers and phones) (default "tunnels")
  -h, --help         help for add
      --json         print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

