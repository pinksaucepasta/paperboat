## pb env reset

Lost password and recovery code: delete your variables and start over

### Synopsis

Deletes every variable you set, for all your machines and for single ones, and the team keys you hold; ask a team admin for those again. Use pb env recover instead if you still have the recovery code.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env reset [flags]
```

### Options

```
  -h, --help                   help for reset
      --json                   print canonical JSON
      --password-file string   read the raw environment password from an absolute owner-only file
      --password-stdin         read the raw environment password from non-interactive stdin
      --recovery-file string   save a newly generated recovery code to a new absolute file path
      --yes                    do not ask for confirmation
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

