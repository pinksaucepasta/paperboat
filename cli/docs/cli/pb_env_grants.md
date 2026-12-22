## pb env grants

Accept team keys other members gave you

### Synopsis

Accept team keys other members gave you

An owner or admin gives you a team's key with pb env team grant. pb env unlock accepts it by itself; sync does it without unlocking again.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

With --json, this command group lists its available commands.

```
pb env grants [flags]
```

### Options

```
  -h, --help   help for grants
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

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env grants sync](pb_env_grants_sync.md)	 - Accept team keys now (pb env unlock does it too)

