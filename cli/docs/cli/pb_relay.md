## pb relay

List the relays your connections may use

### Synopsis

Inspect the relays this computer can use. A relay carries traffic between machines when
they cannot reach each other directly. The list combines the relays Paperboat runs with the
self-hosted relays your account has selected, and shows how long this machine took to reach
each one.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb relay [flags]
```

### Examples

```
  pb relay list
  pb relay list --json
```

### Options

```
  -h, --help   help for relay
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb relay list](pb_relay_list.md)	 - List Paperboat relay regions and self-hosted relays

