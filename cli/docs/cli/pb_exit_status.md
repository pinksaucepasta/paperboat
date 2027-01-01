## pb exit status

Show whether traffic goes through an exit node

### Synopsis

Show the exit node this computer uses, what goes through it and what does not. While the
exit node is offline, or you may no longer use it, web browsing is blocked instead of going
out through your own network. The status also prints the SOCKS5 address for other apps.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb exit status [flags]
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

