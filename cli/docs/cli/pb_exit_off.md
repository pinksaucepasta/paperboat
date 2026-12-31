## pb exit off

Stop sending browser traffic through an exit node

### Synopsis

Stop using the exit node on this computer: within a few seconds the local proxy stops
sending anything to it, and web browsing goes back to your own network.
Running it when no exit node is in use changes nothing and still succeeds.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb exit off [flags]
```

### Options

```
  -h, --help   help for off
      --json   print JSON
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

