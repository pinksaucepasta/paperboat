## pb status

Show whether this computer or a machine is online

### Synopsis

Show this machine's Paperboat state, or the observed status of the machine you name. It is
a snapshot, not a wait: use pb doctor for a deeper check, pb daemon status for the background
service and pb wait to wait for a condition. On a machine that is waiting to be added, status
reports the signed-out state; run pb login.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb status [machine] [flags]
```

### Examples

```
  pb status
  pb status studio
  pb status --json
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

