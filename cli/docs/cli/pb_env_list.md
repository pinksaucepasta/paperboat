## pb env list

List variables and who each is set for

### Synopsis

List your variables and who each is set for; values are never printed. --machine shows what that machine gets and which value it uses when a name is set more than once.

This needs your variables unlocked (pb env unlock). pb env names lists what commands on this machine receive, without the password.

JSON output is supported with --json.

```
pb env list [flags]
```

### Examples

```
  pb env list
  pb env list --machine web-1
  pb env list --team
```

### Options

```
  -h, --help             help for list
      --json             print names as JSON, never values
      --machine string   one of your machines only
      --team             everyone in the active team workspace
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

