## pb inbox decline

Decline an exact team file request

### Synopsis

Decline one pending team file request. The sender is told it was declined and cannot
deliver those files. --generation is optional: without it the command uses the request's
current generation.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb inbox decline <request-id> [flags]
```

### Examples

```
  pb inbox decline request_abc123
  pb inbox decline request_abc123 --json
```

### Options

```
      --generation uint   expected request generation (default: the request's current one)
  -h, --help              help for decline
      --json              print JSON
```

### SEE ALSO

* [pb inbox](pb_inbox.md)	 - See files sent to you and answer requests

