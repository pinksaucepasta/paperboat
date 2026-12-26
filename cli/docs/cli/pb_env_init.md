## pb env init

Set up variables: choose the password that encrypts them

### Synopsis

Set up variables: choose the password that encrypts them

Choose a password; it encrypts your variables and never leaves this computer. Without a recovery code a forgotten password means the variables are lost, so pass --recovery-file to save one in a new file.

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

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

