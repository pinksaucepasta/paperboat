## pb switch

Switch the active Personal or team workspace

### Synopsis

Choose an available workspace for resource discovery and new operations. Running operations and this machine's enrollment remain unchanged. Use Personal for personally owned resources or a team slug for team resources; switching never changes the machine selected for enrollment. The selected workspace is saved for this account and server. A team that needs company sign-in asks first, opens the sign-in page in the browser, or shows its link, and waits until you are signed in; without a terminal or with --json it ends with an error instead. --workspace overrides PAPERBOAT_WORKSPACE, which overrides the saved default; without either, Personal is active.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb switch [workspace] [flags]
```

### Options

```
  -h, --help   help for switch
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

