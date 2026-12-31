## pb domain

Add your own domains to the workspace

### Synopsis

Add a domain you control (example.com or dev.example.com) once. After its DNS records
are in place and it shows verified, any name one level under it (app.example.com) can be used by
tunnels with --domain, with HTTPS from one shared certificate. A domain added with
--for private names your machines instead (homelab.example.com), on your own computers and app machines only.

Add domains you control to the active workspace once, then use any name one level under a verified domain for tunnels (--domain), or one domain for your machines (--for private). Team domains are added and removed by owners and admins.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb domain [flags]
```

### Options

```
  -h, --help   help for domain
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb domain add](pb_domain_add.md)	 - Add a domain and show its DNS records
* [pb domain list](pb_domain_list.md)	 - List the workspace's domains
* [pb domain remove](pb_domain_remove.md)	 - Remove a domain no tunnel uses
* [pb domain show](pb_domain_show.md)	 - Show a domain's DNS records, status and uses
* [pb domain verify](pb_domain_verify.md)	 - Check a domain's DNS now and wait until it is verified

