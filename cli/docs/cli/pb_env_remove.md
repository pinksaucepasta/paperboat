## pb env remove

Forget your variables' keys on this machine

### Synopsis

Forget your variables' keys on this machine

For a machine you no longer unlock variables on. Your variables, your other machines and your account are not changed.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env remove [flags]
```

### Options

```
      --confirm string   exact confirmation phrase: REMOVE LOCAL ENV <account_id>
  -h, --help             help for remove
      --json             print canonical JSON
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

