## pb tunnel route remove

Remove a tunnel route

### Synopsis

Remove one route from a durable tunnel. The tunnel and its other routes keep serving.

Asks before changing anything (y/N). Pass --yes to skip the question; without a terminal
the command needs --yes.

JSON output is supported with --json.

```
pb tunnel route remove <tunnel> <route> [flags]
```

### Examples

```
  pb tunnel route remove web route_xyz
  pb tunnel route remove web route_xyz --yes
```

### Options

```
  -h, --help               help for remove
      --json               print canonical JSON
      --timeout duration   maximum time to wait for operation completion (default 2m0s)
      --wait               wait for the operation to reach a terminal state
      --yes                do not ask for confirmation
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --ephemeral          use the temporary preview lifecycle
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel route](pb_tunnel_route.md)	 - Manage tunnel routes

