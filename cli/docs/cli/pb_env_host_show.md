## pb env host show

Show whether a machine has received its variables

### Synopsis

PUBLISHED means the variables were sent, encrypted for this machine; APPLIED means the machine reported using them. Use --machine for another of your machines. Values are never shown here.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env host show [flags]
```

### Options

```
  -h, --help             help for show
      --json             print host delivery metadata without ciphertext or keys
      --machine string   machine name or ID; defaults to this enrolled machine
```

### SEE ALSO

* [pb env host](pb_env_host.md)	 - Check whether a machine has received its variables

