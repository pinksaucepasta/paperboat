## pb env recovery

Create, replace or turn off the recovery code

### Synopsis

Create, replace or turn off the recovery code

--recovery-file makes a new code and saves it in that file; an older code stops working. --disable turns it off: a forgotten password then means your variables are lost.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env recovery [flags]
```

### Options

```
      --disable                disable recovery-code access to the current vault
  -h, --help                   help for recovery
      --json                   print canonical JSON
      --recovery-file string   save a newly generated recovery code to a new absolute file path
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

