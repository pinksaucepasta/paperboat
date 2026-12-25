## pb logout

Sign out on this computer

### Synopsis

Sign out on this computer

Revoke and remove the current CLI client session. If the server cannot be reached, the command reports the pending revocation so it can be retried.

JSON output is supported with --json.

```
pb logout [flags]
```

### Options

```
  -h, --help   help for logout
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

