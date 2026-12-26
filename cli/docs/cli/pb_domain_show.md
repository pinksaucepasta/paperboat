## pb domain show

Show a domain's DNS records, status and uses

### Synopsis

Show one domain: its DNS records, verification state, certificate state and expiry, the fix
for a failed check, and the tunnels that use it. Name it by hostname or ID; case
and a trailing dot are ignored.

```
pb domain show <domain> [flags]
```

### Examples

```
  pb domain show dev.example.test
  pb domain show dev.example.test --json
```

### Options

```
  -h, --help   help for show
      --json   print JSON
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

