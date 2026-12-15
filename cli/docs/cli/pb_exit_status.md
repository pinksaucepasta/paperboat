## pb exit status

Show whether traffic goes through an exit node

### Synopsis

Show the exit node this computer uses and whether anything goes through it now. An exit
node that went offline, or that the policy no longer allows you, carries nothing: your apps
then use your own network, and the status says so. Only browsers and proxy-aware apps ever
go through an exit node.

JSON output is supported with --json.

```
pb exit status [flags]
```

### Options

```
  -h, --help   help for status
      --json   print JSON
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb exit](pb_exit.md)	 - Send browser traffic through one of your machines

