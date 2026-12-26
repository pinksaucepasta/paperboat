## pb wait

Wait for a machine readiness condition

### Synopsis

Wait until a machine satisfies a readiness condition chosen with --for. runtime waits for an
eligible runtime that is ready or degraded. transport (the default) also probes an authenticated
connection to the machine. ssh also waits for managed SSH to be ready. --timeout bounds the wait
(up to 24h); mere connectivity is never treated as readiness.

Exit status: 0 ready, 203 timed out, 205 cancelled, 1 any other failure.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb wait <machine> [flags]
```

### Examples

```
  pb wait studio
  pb wait studio --for ssh --timeout 10m
  pb wait studio --json
```

### Options

```
      --for string         readiness condition: runtime, transport, or ssh (default "transport")
  -h, --help               help for wait
      --json               print JSON
      --timeout duration   maximum time to wait (default 5m0s)
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

