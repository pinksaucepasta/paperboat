## pb inbox approve

Approve an exact team file request

### Synopsis

Approve one pending team file request. The sender can then deliver exactly the files in the
request, no others. File names are checked against this computer's rules first, and a request
this system cannot store is refused before it is approved.

--generation is optional: without it the command uses the request's current generation. Pass it
to approve only if the request has not changed since you looked at it.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb inbox approve <request-id> [flags]
```

### Examples

```
  pb inbox requests
  pb inbox approve request_abc123
```

### Options

```
      --generation uint   expected request generation (default: the request's current one)
  -h, --help              help for approve
      --json              print JSON
```

### SEE ALSO

* [pb inbox](pb_inbox.md)	 - See files sent to you and answer requests

