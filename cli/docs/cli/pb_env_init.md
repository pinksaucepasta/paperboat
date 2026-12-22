## pb env init

Set up variables: choose the password that encrypts them

### Synopsis

Set up variables: choose the password that encrypts them

Choose a password; it encrypts your variables and never leaves this computer. Without a recovery code a forgotten password means the variables are lost, so pass --recovery-file to save one in a new file.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env init [flags]
```

### Options

```
  -h, --help                   help for init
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

