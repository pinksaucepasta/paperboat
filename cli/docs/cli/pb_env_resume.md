## pb env resume

Finish a change that was interrupted

### Synopsis

Finish a change that was interrupted

Run this when a command says a change is still pending, for example after losing the connection. It sends exactly what was left and updates machines that are still waiting.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env resume [flags]
```

### Options

```
  -h, --help   help for resume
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

