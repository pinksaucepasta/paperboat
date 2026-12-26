## pb wake

Wake a published LAN host with Wake-on-LAN

### Synopsis

Ask the machine that published a LAN host to send it a Wake-on-LAN magic packet. The
machine must be online on the same network as the host. It learns how to wake the host the
first time it sees it turned on. <service> is <name>.<machine> or its id.

```
pb wake <service> [flags]
```

### Examples

```
  pb wake nas.homelab
```

### Options

```
  -h, --help   help for wake
      --json   print JSON
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

