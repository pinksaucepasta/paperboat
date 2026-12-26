## pb env recover

Forgot the password: use the recovery code to set a new one

### Synopsis

Asks for the recovery code you saved, then for a new password. The old code stops working; the new one is saved in the file you name with --recovery-file.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

