## pb discover

Find hosts on a machine's network to publish

### Synopsis

Ask a machine to look at its local network and list what it sees: the neighbour
table and devices that announce names over mDNS. It never sweeps ports. Each device is
shown with a ready pb service publish command. The machine greets the addresses near it first,
so quiet devices show up too. pb waits up to 30 seconds; results are kept for 24 hours.

JSON output is supported with --json.

```
pb discover <machine> [flags]
```

### Examples

```
  pb discover homelab
  pb discover homelab --json
```

### Options

```
  -h, --help   help for discover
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

* [pb](pb.md)	 - Your machines, terminals, links and files

