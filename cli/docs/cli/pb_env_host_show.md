## pb env host show

Show whether a machine has received its variables

### Synopsis

Show whether a machine has received its variables

PUBLISHED means the variables were sent, encrypted for this machine; APPLIED means the machine reported using them. Use --machine for another of your machines.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env host show [flags]
```

### Options

```
  -h, --help             help for show
      --json             print host delivery metadata without ciphertext or keys
      --machine string   machine name or ID; defaults to this enrolled machine
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env host](pb_env_host.md)	 - Check whether a machine has received its variables

