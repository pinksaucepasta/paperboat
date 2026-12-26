## pb domain list

List the workspace's domains

### Synopsis

List the workspace's domains with their DNS verification state, certificate state and how many
tunnels use each. pb domain show has the DNS records. With --json the output is {"items": [...]}.

```
pb domain list [flags]
```

### Examples

```
  pb domain list
  pb domain list --json
```

### Options

```
  -h, --help   help for list
      --json   print JSON
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

