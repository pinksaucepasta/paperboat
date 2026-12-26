## pb edge

Inspect the regions tunnels are served from

### Synopsis

Inspect the regions that serve the active workspace's tunnels: Paperboat's
regions, or the regions of the self-hosted servers you selected. Listing a region never grants
a route admission.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb edge [flags]
```

### Examples

```
  pb edge list
  pb edge list --workspace acme --json
```

### Options

```
  -h, --help   help for edge
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb edge list](pb_edge_list.md)	 - List the regions tunnels are served from

