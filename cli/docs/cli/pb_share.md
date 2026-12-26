## pb share

Make one web link to files and folders

### Synopsis

Make one web link to files and folders. Whoever has the link opens it in a browser, without
Paperboat. A page, picture, PDF or text opens there and other files download; a folder, or several
files (at most 100 in one link), shows as a list. A page runs no scripts. To share an app or a website, share its port with pb tunnel.

The files are copied into this computer's Paperboat Inbox, which serves the link, so this computer has
to stay on. With --on the files go to that machine of yours first and it serves the link, also while
this computer is off. The link shows the copy: later changes to your files are not in it.

It is public unless your workspace's policy sets another default (default_access). On the Free plan a
public link is open only to you and the people you add, who sign in. --public, --private (only you)
and --team (teammates you grant) choose for this one, and --allow adds people by email. The link ends
after 24 hours, or sooner with --ttl. Plan limits apply only on a server with plans.

A link is a tunnel: pb tunnel list shows yours, pb tunnel delete stops one, and pb tunnel access
changes who can open it. The files stay in the Inbox when the link ends.

JSON output is supported with --json.

```
pb share <path...> [--on <machine>] [flags]
```

### Examples

```
  pb share report.pdf
  pb share ./photos --on homelab
  pb share report.pdf --allow ana@example.com --ttl 2h
  pb share report.pdf data.csv ./photos --private --json
  pb tunnel list
  pb tunnel delete tunnel_abc123
```

### Options

```
      --public          let anyone with the link open it (on Free, only you and the people you add)
      --private         only you can open it
      --team            teammates you grant access can open it
      --allow strings   let these people open it too, after signing in: email addresses or *@domain (comma-separated or repeatable; implies --private)
      --ttl duration    how long the link stays up, such as 30m or 24h; at most 24h (default 24h0m0s)
      --on string       machine of yours that gets the files and serves the link (default: this computer)
      --json            print the link as JSON to stdout and progress events to stderr
  -h, --help            help for share
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

