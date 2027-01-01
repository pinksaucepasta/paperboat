## pb auth status

Show the active Paperboat account

### Synopsis

Report the active account and session for the configured server. Use this before an account-scoped operation to check which identity the CLI will use. With no active session it says so; sign in with pb login.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb auth status [flags]
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb auth](pb_auth.md)	 - Show and manage the signed-in account

