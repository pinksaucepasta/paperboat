## pb install

Install this executable and its local service

### Synopsis

Install this executable and its local service

Install this executable and its local background service on the current machine. It installs the one system pb at /usr/lib/paperboat/pb on Linux and under /Library/Application Support/Paperboat/bin on macOS, linked from /usr/local/bin/pb; use pb service status after installation to inspect the supervised daemon.

JSON output is supported with --json.

```
pb install [flags]
```

### Examples

```
  pb install
  pb install --json
```

### Options

```
  -h, --help          help for install
      --json          print installation result as JSON
      --no-menu-bar   leave out the menu bar app (on by default where a desktop exists); pb install without it adds the app back
```

### Options inherited from parent commands

```
      --config string      path to the CLI config file
      --no-customization   ignore local shortcuts, command defaults, and TUI preferences
      --server string      paperboat-server base URL override
      --workspace string   resource workspace selector: personal or a team slug
```

### SEE ALSO

* [pb](pb.md)	 - Open Paperboat or connect to an environment terminal

