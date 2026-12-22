## pb env set

Set a variable; the value is typed hidden or read from stdin or a file

### Synopsis

Set a variable for all your machines, one machine (--machine) or your team (--team). Setting a name again replaces its value. New terminals and commands get the change.

JSON output is supported with --json.

```
pb env set <name> [flags]
```

### Examples

```
  pb env set API_KEY
  pb env set API_KEY --machine web-1
  printf %s "$SECRET" | pb env set API_KEY --value-stdin
```

### Options

```
  -h, --help                help for set
      --json                print the result as JSON, never the value
      --machine string      one of your machines only
      --team                everyone in the active team workspace
      --value-file string   read the value from a file (absolute path), exactly as it is
      --value-stdin         read the value from stdin, exactly as sent
      --vault string        a vault that recipes read (pb env vault list)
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

