## pb tunnel delete

Delete endpoints and routes while preserving user DNS records

### Synopsis

Delete a tunnel with its endpoints, routes and domain bindings. DNS records you keep
at your own provider are not touched, and audit history stays.

Asks before changing anything (y/N). Pass --yes to skip the question; without a terminal
the command needs --yes.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb tunnel delete <tunnel> [flags]
```

### Examples

```
  pb tunnel delete web
  pb tunnel delete web --yes --json
```

### Options

```
  -h, --help               help for delete
      --json               print canonical JSON
      --timeout duration   maximum time to wait for operation completion (default 2m0s)
      --wait               wait for the operation to reach a terminal state
      --yes                do not ask for confirmation
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

