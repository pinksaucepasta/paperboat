## pb ssh trust

Let managed SSH on this Windows computer trust your Paperboat account (administrator)

### Synopsis

Let managed SSH on this Windows computer trust a Paperboat account.

On Windows, Paperboat's SSH server trusts only certificate authorities the server signed for one owner account, confirmed by an administrator: pb pair and recipe pairing name it. When pb ssh to this machine says to run pb ssh trust, run it in an elevated terminal (Run as administrator). It asks you to sign in in a browser with the account to trust (your saved session is not used), shows that account's email and id and asks you to confirm; the Paperboat service checks the sign-in with the server itself. Outside a terminal pass --yes with that --account id.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb ssh trust [flags]
```

### Options

```
      --account string   the account id --yes must match
  -h, --help             help for trust
      --yes              trust without asking (needs --account; counts only when started from an elevated terminal)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb ssh](pb_ssh.md)	 - Connect to a machine with OpenSSH

