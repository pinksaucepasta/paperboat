## pb auth

Show and manage the signed-in account

### Synopsis

Sign-in credentials are stored in the selected local profile for its configured Paperboat server; a missing or rejected session must be repaired with pb login before protected resources can be used. Use status to inspect the active profile. Sign in with pb login, sign out with pb logout and choose Personal or a team with pb switch. Installation tokens remain part of machine setup, not interactive login.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb auth [flags]
```

### Options

```
  -h, --help   help for auth
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files
* [pb auth status](pb_auth_status.md)	 - Show the active Paperboat account

