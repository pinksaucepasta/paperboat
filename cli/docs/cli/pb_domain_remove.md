## pb domain remove

Remove a domain no tunnel or preview uses

### Synopsis

Remove a domain from the workspace. A domain that a tunnel or preview still uses is refused,
and the message names the hostnames to remove first (pb tunnel domain remove). DNS records at
your provider are not touched; delete them there.

Asks before changing anything (y/N). Pass --yes to skip the question; without a terminal
the command needs --yes.

JSON output is supported with --json.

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

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb domain](pb_domain.md)	 - Add your own domains to the workspace

