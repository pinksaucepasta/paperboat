## pb env rotate cancel

Cancel an unfinished key replacement

### Synopsis

Drops a key replacement that was interrupted before it finished, so you can start again. A finished one cannot be undone. Your variables and password stay unchanged; only the interrupted replacement is dropped.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env rotate cancel [flags]
```

### Options

```
  -h, --help   help for cancel
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb env rotate](pb_env_rotate.md)	 - Replace your encryption key; your variables stay

