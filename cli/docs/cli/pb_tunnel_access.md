## pb tunnel access

Show or change who can open this tunnel

### Synopsis

Without anything else, show who can open this tunnel. Name public (anyone with the link), private
(only you and the people you add) or team (teammates you grant access) to change it. The address stays
the same, and people a stricter choice shuts out are signed out at once.

--allow and --remove add and take off people by email address or *@domain; they sign in with that
email. On a private tunnel they are the only ones who get in besides you. On a public one the list decides
who can open it in a browser; APIs, webhooks and other programs keep passing without signing in. A tunnel with several HTTP
routes has a list per route: name one with --route.

JSON output is supported with --json.

```
pb tunnel access <tunnel> [public|private|team] [flags]
```

### Examples

```
  pb tunnel access web
  pb tunnel access web private --allow ana@example.com
  pb tunnel access web --allow '*@example.com' --remove ana@example.com
  pb tunnel access web public
```

### Options

```
      --allow strings    also let these people in, after signing in: email addresses or *@domain (comma-separated or repeatable)
  -h, --help             help for access
      --json             print who can open it as JSON
      --remove strings   take these people off the list (comma-separated or repeatable)
      --route string     route ID or name whose people to change (needed when the tunnel has several HTTP routes)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --ephemeral          use the temporary preview lifecycle
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb tunnel](pb_tunnel.md)	 - Share a port on an address that stays the same

