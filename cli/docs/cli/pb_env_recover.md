## pb env recover

Forgot the password: use the recovery code to set a new one

### Synopsis

Forgot the password: use the recovery code to set a new one

Asks for the recovery code you saved, then for a new password. The old code stops working; the new one is saved in the file you name with --recovery-file.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env recover [flags]
```

### Options

```
  -h, --help                         help for recover
      --json                         print canonical JSON
      --password-file string         read the raw environment password from an absolute owner-only file
      --password-stdin               read the raw environment password from non-interactive stdin
      --recovery-file string         save a newly generated recovery code to a new absolute file path
      --recovery-input-file string   read the old recovery code from an absolute owner-only file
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

