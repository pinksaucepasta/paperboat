## pb env reset

Lost password and recovery code: delete your variables and start over

### Synopsis

Lost password and recovery code: delete your variables and start over

Deletes every variable you set, for all your machines and for single ones, and the team keys you hold; ask a team admin for those again. Use pb env recover instead if you still have the recovery code.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env reset [flags]
```

### Options

```
      --confirm string         exact confirmation phrase: RESET ENV <account_id>
  -h, --help                   help for reset
      --json                   print canonical JSON
      --password-file string   read the raw environment password from an absolute owner-only file
      --password-stdin         read the raw environment password from non-interactive stdin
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

