## pb env unset

Remove a variable

### Synopsis

Remove the value set for all your machines, or for one machine (--machine) or your team (--team). Only that value goes: one set for another place stays, and is then the one your machines use. Open terminals keep the old value.

JSON output is supported with --json.

```
pb env unset <name> [flags]
```

### Examples

```
  pb env unset API_KEY
  pb env unset API_KEY --machine web-1
```

### Options

```
  -h, --help             help for unset
      --json             print the result as JSON
      --machine string   one of your machines only
      --team             everyone in the active team workspace
      --vault string     a vault that recipes read (pb env vault list)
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

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

