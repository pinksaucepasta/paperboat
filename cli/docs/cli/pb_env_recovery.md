## pb env recovery

Create, replace or turn off the recovery code

### Synopsis

--recovery-file makes a new code and saves it in that file; an older code stops working. --disable turns it off: a forgotten password then means your variables are lost.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

