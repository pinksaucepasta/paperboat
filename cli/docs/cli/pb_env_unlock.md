## pb env unlock

Unlock your variables on this machine

### Synopsis

Asks for the password, or reads it with --password-stdin or --password-file. It stays unlocked until pb env lock or a sign-out. The keys are in this computer's keychain; on Linux without one they stay in memory, and a restart locks them. Team keys waiting for you are accepted.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

