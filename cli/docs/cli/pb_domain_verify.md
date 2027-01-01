## pb domain verify

Check a domain's DNS now and wait until it is verified

### Synopsis

Ask the server to check the domain's DNS now and wait (up to --timeout) until it is verified and its certificate is issued, or show why not.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb domain verify <domain> [flags]
```

### Examples

```
  pb domain verify dev.example.com
  pb domain verify dev.example.com --timeout 10m
```

### Options

```
  -h, --help               help for verify
      --json               print JSON
      --timeout duration   how long to wait for verification and the certificate (default 2m0s)
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

