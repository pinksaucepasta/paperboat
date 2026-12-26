## pb domain remove

Remove a domain no tunnel uses

### Synopsis

Remove a domain from the workspace. A domain that a tunnel still uses is refused,
and the message names the hostnames to remove first (pb tunnel domain remove). DNS records at
your provider are not touched; delete them there.

Asks before changing anything (y/N). Pass --yes to skip the question; without a terminal
the command needs --yes.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb domain remove <domain> [flags]
```

### Examples

```
  pb domain remove dev.example.com
  pb domain remove dev.example.com --yes
```

### Options

```
  -h, --help   help for remove
      --json   print JSON
      --yes    do not ask for confirmation
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

