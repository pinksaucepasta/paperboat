## pb env set

Set a variable; the value is typed hidden or read from stdin or a file

### Synopsis

Set a variable for all your machines, one machine (--machine) or your team (--team). Setting a name again replaces its value. New terminals and commands get the change.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb env set <name> [flags]
```

### Examples

```
  pb env set API_URL --value-file api-url.txt
  pb env set API_URL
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

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team

