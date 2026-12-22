## pb env grants sync

Accept team keys now (pb env unlock does it too)

### Synopsis

Accept team keys now (pb env unlock does it too)

Takes the team keys waiting for this account, so the team's variables reach your machines. Your variables must be unlocked on this machine.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env grants sync [flags]
```

### Options

```
  -h, --help   help for sync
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

* [pb env grants](pb_env_grants.md)	 - Accept team keys other members gave you

