## pb session delete

Delete a closed terminal session record

### Synopsis

Delete a closed non-default terminal session record, or use --all for all such records on the machine. Close a running terminal first. It asks before deleting; pass --yes to skip the question, and without a terminal the command needs --yes.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb session delete <machine> [<session>] [flags]
```

### Examples

```
  pb session delete Studio sess-1234
  pb session delete Studio --all --yes
```

### Options

```
      --all    delete all sessions on the machine
  -h, --help   help for delete
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb session](pb_session.md)	 - List, reopen, share and close terminal sessions

