## pb scp

Run scp with Paperboat machine resolution

### Synopsis

Run the system scp with Paperboat machine names. Every argument is passed to scp unchanged:
pb parses no flags of its own. An operand written [user@]machine:path is replaced with the
machine's managed SSH address; other operands (local paths, URLs, Windows drive paths) are left
alone. At least one operand must name a machine. Host identity checks stay on, and you must be
signed in with the machine paired.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb scp <standard scp arguments...> [flags]
```

### Examples

```
  pb scp homelab:/var/log/app.log .
  pb scp ./bundle.tar.gz deploy@homelab:/srv/app/
  pb scp -r homelab:/srv/data ./backup/
```

### Options

```
  -h, --help   help for scp
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

