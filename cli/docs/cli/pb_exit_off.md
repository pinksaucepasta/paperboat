## pb exit off

Stop sending browser traffic through an exit node

### Synopsis

Stop using the exit node on this computer: within a few seconds the local proxy stops
sending anything to it, and browsers and proxy-aware apps go back to your own network.
Running it when no exit node is in use changes nothing and still succeeds.

JSON output is supported with --json.

```
pb exit off [flags]
```

### Options

```
  -h, --help   help for off
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

