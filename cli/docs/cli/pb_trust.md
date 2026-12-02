## pb trust

Set up browser HTTPS for local services (shows the certificate prompt again)

### Synopsis

Set up browser HTTPS for *.<local access domain> URLs. Runs only the certificate trust step that install runs:
on a Mac it shows the certificate dialog again (approve it with your admin password at the Mac's screen).
Nothing else is changed; when browser HTTPS is already set up it says so and does nothing.

This command does not support --json output; it rejects that mode before execution. Use --help --json for structured command help.

```
pb trust [flags]
```

### Options

```
  -h, --help   help for trust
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

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

