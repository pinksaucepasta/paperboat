## pb tunnel extend

Move a tunnel's time limit to now plus --ttl

### Synopsis

Move a tunnel's time limit to now plus --ttl, for example 24h. Use it when
pb tunnel status says the tunnel expired; it serves again once the change applies.

A change returns once the request is accepted, and the tunnel may still be connecting. Pass
--wait to wait (at most --timeout, default 2m, 1s to 10m) until it finishes, or check pb tunnel
status.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a local app, and manage every link you made

