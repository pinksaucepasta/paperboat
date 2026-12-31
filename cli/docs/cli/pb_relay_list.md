## pb relay list

List Paperboat relay regions and self-hosted relays

### Synopsis

List the relays this computer can use: Paperboat's relay regions from the signed network
authority and your own relays. Paperboat's relays are shown once per region; your own
relays are listed by name. In mixed mode both appear. In self-hosted-only mode only your
own relays appear, including unavailable ones, and Paperboat's regions are never used
instead. In managed-only mode only Paperboat's relay regions appear.

STATUS is reported_ready when the control plane lists a relay of the region ready and either
its signed observation is under 15 seconds old or this machine reached it within the last
5 minutes; it is not a live connection test. LATENCY is the best connect time this
machine last measured to the region's relays, as its daemon reported it (measured about every
15 minutes, shown while under an hour old). It is "-" until a measurement exists. The numbers
are for display and never choose a path.

Sign-in and the local daemon are required. With --json the output is paperboat.relay-list/v1:
the pool mode and the relays, each with latency_ms once measured.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb relay list [flags]
```

### Examples

```
  pb relay list
  pb relay list --json
```

### Options

```
  -h, --help   help for list
      --json   print JSON
```

### SEE ALSO

* [pb relay](pb_relay.md)	 - List the relays your connections may use

