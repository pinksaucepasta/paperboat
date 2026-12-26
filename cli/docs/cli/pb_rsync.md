## pb rsync

Run rsync with Paperboat machine resolution

### Synopsis

Run the system rsync with Paperboat machine names. Every argument is passed to rsync
unchanged; pb parses no flags of its own. An operand written [user@]machine:path is replaced
with the machine's managed SSH address; at least one operand must name a machine. A drive-letter
path on a Windows machine is converted to the absolute form rsync reads. What is copied or
deleted, and the exit status, are rsync's: read the command line before using --delete.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb rsync <standard rsync arguments...> [flags]
```

### Examples

```
  pb rsync -avz homelab:/srv/app/ ./app/
  pb rsync -avz ./dist/ deploy@homelab:/srv/app/
  pb rsync -avz --delete homelab:C:/data/ ./data/
```

### Options

```
  -h, --help   help for rsync
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

