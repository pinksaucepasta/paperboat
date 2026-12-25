## pb auth

Show and manage the signed-in account

### Synopsis

Show and manage the signed-in account

Use status to inspect the active profile. Sign in with pb login, sign out with pb logout and choose Personal or a team with pb switch. Installation tokens remain part of machine setup, not interactive login.

With --json, this command group lists its available commands.

```
pb auth [flags]
```

### Options

```
  -h, --help   help for auth
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb auth status](pb_auth_status.md)	 - Show the active Paperboat account

