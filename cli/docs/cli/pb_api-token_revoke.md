## pb api-token revoke

Revoke an API token

### Synopsis

Revoke an API token by name or id. Requests that use it fail from then on.
You can revoke your own tokens; owners and admins can revoke any member's.
A name shared by several members' tokens must be given as an id. Without
--yes, the command asks for confirmation first.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb api-token revoke <name|id> [flags]
```

### Examples

```
  pb api-token revoke deploy
  pb api-token revoke apitok_123 --yes
```

### Options

```
  -h, --help   help for revoke
      --yes    revoke without asking
```

### SEE ALSO

* [pb api-token](pb_api-token.md)	 - Create, list and revoke workspace API tokens

