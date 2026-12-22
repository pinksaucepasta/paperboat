## pb env rotate cancel

Cancel an unfinished key replacement

### Synopsis

Cancel an unfinished key replacement

Drops a key replacement that was interrupted before it finished, so you can start again. A finished one cannot be undone.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env rotate cancel [flags]
```

### Options

```
      --confirm string   exact confirmation phrase: CANCEL ENV ROTATE <account_id>
  -h, --help             help for cancel
      --json             print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env rotate](pb_env_rotate.md)	 - Replace your encryption key; your variables stay

