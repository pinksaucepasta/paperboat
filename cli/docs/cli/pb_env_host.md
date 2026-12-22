## pb env host

Check whether a machine has received its variables

### Synopsis

Check whether a machine has received its variables

Machines receive variables by themselves. Use show when a value you set does not appear on one.

Values are encrypted on your computer before they are sent; Paperboat stores only the encrypted form, and no command prints a value.

With --json, this command group lists its available commands.

```
pb env host [flags]
```

### Options

```
  -h, --help   help for host
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --json               print machine-readable JSON
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb env](pb_env.md)	 - Set environment variables for your machines or your team
* [pb env host show](pb_env_host_show.md)	 - Show whether a machine has received its variables

