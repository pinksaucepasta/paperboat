## pb set

Change which account uses Paperboat on this computer (administrator)

### Synopsis

Change which local account uses Paperboat on this computer (administrator only). The Paperboat service stops its host and terminals, hands the state directory to the named account, records it in the install record and starts again as that account. Run it with sudo, or from an administrator terminal on Windows.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb set --user NAME [flags]
```

### Options

```
  -h, --help          help for set
      --json          print JSON
      --user string   the local account that uses Paperboat on this computer
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

