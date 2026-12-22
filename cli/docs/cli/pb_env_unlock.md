## pb env unlock

Unlock your variables on this machine

### Synopsis

Unlock your variables on this machine

Asks for the password, or reads it with --password-stdin or --password-file. The keys stay in this computer's keychain; on Linux without one they stay in memory for 15 minutes, and a restart locks them. Team keys waiting for you are accepted.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

JSON output is supported with --json.

```
pb env unlock [flags]
```

### Options

```
  -h, --help                   help for unlock
      --json                   print canonical JSON
      --password-file string   read the raw environment password from an absolute owner-only file
      --password-stdin         read the raw environment password from non-interactive stdin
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

