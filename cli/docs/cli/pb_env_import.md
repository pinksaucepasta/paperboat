## pb env import

Set every variable in a .env file

### Synopsis

Set every variable in a .env file for all your machines, one machine (--machine), your team (--team) or a vault (--vault), in one step: all of them or none. Names already set there get the file's value; others stay. Use - to read stdin. The file is not changed.

JSON output is supported with --json.

```
pb env import <file> [flags]
```

### Examples

```
  pb env import .env
  pb env import .env.production --team
  pb env import - --machine web-1 < .env
```

### Options

```
  -h, --help             help for import
      --json             print the imported and skipped names as JSON, never values
      --machine string   one of your machines only
      --team             everyone in the active team workspace
      --vault string     a vault that recipes read (pb env vault list)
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

