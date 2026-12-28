## pb sftp

Run sftp with Paperboat machine resolution

### Synopsis

Run the system sftp with Paperboat machine names. Every argument is passed to sftp
unchanged; pb parses no flags of its own. The destination is the first argument that is not an
option (after -- if present), written [user@]machine with an optional :path, and it is replaced
with the machine's managed SSH address. Host identity checks stay on.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb sftp <standard sftp arguments...> [flags]
```

### Examples

```
  pb sftp homelab
  pb sftp deploy@homelab:/srv/app
  pb sftp -P 2222 homelab
```

### Options

```
  -h, --help   help for sftp
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

