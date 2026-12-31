## pb team sso setup

Open the WorkOS Admin Portal to verify a domain and connect your identity provider

### Synopsis

Print, and open in a browser where possible, a short-lived WorkOS Admin Portal link for one setup step. Use --step domain to verify a domain with a DNS TXT record, then --step sso to connect the identity provider with the guide for your provider. The team needs enough seats; the first run creates its WorkOS organization.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb team sso setup <team> [flags]
```

### Examples

```
  pb team sso setup acme
```

### Options

```
  -h, --help          help for setup
      --step string   domain (verify a domain) or sso (connect the identity provider) (default "sso")
```

### SEE ALSO

* [pb team sso](pb_team_sso.md)	 - Single sign-on for a team (owners and admins)

