## pb env unset

Remove one environment variable

### Synopsis

Remove one environment variable

Delete one ENV name from the selected personal, team, or host scope. The confirmation names the entry. Authorized devices receive refreshed encrypted layers with the deleted value omitted; running processes retain their environment.

ENV values are encrypted before they leave the client. The interactive picker separates shared Team globals, your private member globals, and device overrides in the active workspace; commands select exact scopes explicitly; list output shows metadata rather than secret values. Unlock the local vault when a key operation requires it.

JSON output is supported with --json.

```
pb env unset <name> [flags]
```

### Examples

```
  pb env unset API_URL
  pb env unset API_URL --yes
```

### Options

```
  -h, --help             help for unset
      --json             print redacted JSON metadata
      --machine string   Private device override in the active workspace; omitted uses your global values
      --team string      team scope; cannot be combined with --machine
      --vault string     remove the name from this named vault instead of your ENV
      --yes              do not ask for confirmation
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set encrypted environment variables for your machines

