## pb tunnel extend

Move a durable tunnel's time limit to now plus --ttl

### Synopsis

Move a durable tunnel's time limit to now plus --ttl, for example 24h. Use it when
pb tunnel status says the tunnel expired; it serves again once the change applies.

A change returns once the request is accepted, and the tunnel may still be connecting. Pass
--wait to wait (at most --timeout, default 2m, 1s to 10m) until it finishes, or check pb tunnel
status.

JSON output is supported with --json.

```
pb tunnel extend <tunnel> --ttl <time> [flags]
```

### Examples

```
  pb tunnel extend web --ttl 720h
  pb tunnel extend tunnel_abc123 --ttl 24h --wait
```

### Options

```
  -h, --help               help for extend
      --json               print canonical JSON
      --timeout duration   maximum time to wait for operation completion (default 2m0s)
      --ttl duration       how long the link stays up from now, such as 24h
      --wait               wait for the operation to reach a terminal state
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a port on an address that stays the same

