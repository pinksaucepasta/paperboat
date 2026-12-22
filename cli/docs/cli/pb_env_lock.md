## pb env lock

Lock your variables on this machine

### Synopsis

Lock your variables on this machine

Removes the unlocked keys from this machine's memory or keychain. Machines keep the values they already have; pb env unlock opens your variables again.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env lock [flags]
```

### Options

```
  -h, --help   help for lock
      --json   print canonical JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

