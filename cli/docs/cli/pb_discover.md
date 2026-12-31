## pb discover

Find hosts on a machine's network to publish

### Synopsis

Ask a machine to look at its local network and list what it sees: the neighbour
table and devices that announce names over mDNS. It never sweeps ports. Each device is
shown with a ready pb service publish command. The machine greets the addresses near it first,
so quiet devices show up too. pb waits up to 30 seconds; results are kept for 24 hours.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

