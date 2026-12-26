## pb session close

Close one or all terminal sessions

### Synopsis

Close one selected terminal session or every applicable session with --all. Closing ends the remote process and deletes its recent output; the closed record remains temporarily. It asks before changing anything; pass --yes to skip the question, and without a terminal the command needs --yes.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session close <machine> [<session>] [flags]
```

### Examples

```
  pb session close Studio sess-1234
  pb session close Studio --all
  pb session close Studio --all --yes
```

### Options

```
      --all    close all sessions on the machine
  -h, --help   help for close
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

