## pb preview access

Show or change who can open this preview

### Synopsis

Without anything else, show who can open this preview. Name public (anyone with the link), private
(only you and the people you add) or team (teammates you grant access) to change it. The address stays
the same, and people a stricter choice shuts out are signed out at once.

--allow and --remove add and take off people by email address or *@domain; they sign in with that
email. On a private preview they are the only ones who get in besides you. On a public one the list decides
who can open it in a browser; APIs, webhooks and other programs keep passing without signing in.

JSON output is supported with --json.

```
pb preview access <preview> [public|private|team] [flags]
```

### Examples

```
  pb preview access preview_abc123
  pb preview access preview_abc123 private --allow ana@example.com
  pb preview access preview_abc123 --allow '*@example.com' --remove ana@example.com
  pb preview access preview_abc123 public
```

### Options

```
      --allow strings    also let these people in, after signing in: email addresses or *@domain (comma-separated or repeatable)
  -h, --help             help for access
      --json             print who can open it as JSON
      --remove strings   take these people off the list (comma-separated or repeatable)
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb preview](pb_preview.md)	 - Expose a local target through a temporary preview

