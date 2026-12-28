## pb resolve

Resolve a peer machine's loopback address and forwarded ports

### Synopsis

Ask the local daemon to resolve a peer machine query into authorized address, forwarding, and tag information. The IP is the address this computer's ports for that machine listen on: connect any TCP or UDP app (a database, SSH, a game server) to that IP and port. Machine names resolve to the local web gateway and reach HTTP, HTTPS and WebSocket only. This reports locally known peer state; it does not approve a new machine.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb resolve <query> [flags]
```

### Examples

```
  pb resolve studio
  pb resolve studio --json
```

### Options

```
  -h, --help   help for resolve
      --json   print JSON
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

