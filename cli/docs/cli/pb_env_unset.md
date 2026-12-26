## pb env unset

Remove a variable

### Synopsis

Remove the value set for all your machines, or for one machine (--machine) or your team (--team). Only that value goes: one set for another place stays, and is then the one your machines use. Open terminals keep the old value.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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
      --json             print the result as JSON
      --machine string   one of your machines only
      --team             everyone in the active team workspace
      --vault string     a vault that recipes read (pb env vault list)
      --yes              do not ask for confirmation
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

