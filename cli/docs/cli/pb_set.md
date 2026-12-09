## pb set

Change which account uses Paperboat on this computer (administrator)

### Synopsis

Change which account uses Paperboat on this computer (administrator)

Change which local account uses Paperboat on this computer (administrator only). The Paperboat service stops its host and terminals, hands the state directory to the named account, records it in the install record and starts again as that account. Run it with sudo, or from an administrator terminal on Windows.

JSON output is supported with --json.

```
pb set --user NAME [flags]
```

### Options

```
  -h, --help          help for set
      --json          print JSON
      --user string   the local account that uses Paperboat on this computer
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

