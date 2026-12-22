## pb env rotate

Replace your encryption key; your variables stay

### Synopsis

Replace your encryption key; your variables stay

Encrypts every variable again with a new key, for example after losing a computer that had them unlocked. Your password and recovery code stay the same.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env rotate [flags]
```

### Options

```
  -h, --help   help for rotate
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

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env rotate cancel](pb_env_rotate_cancel.md)	 - Cancel an unfinished key replacement

