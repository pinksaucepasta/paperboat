## pb install

Install this executable and its local service

### Synopsis

Install this executable and its local background service on the current machine. It installs the one system pb at /usr/lib/paperboat/pb on Linux and under /Library/Application Support/Paperboat/bin on macOS, linked from /usr/local/bin/pb, and at C:\Program Files\Paperboat\bin\pb.exe on Windows; use pb daemon status after installation to inspect the supervised daemon.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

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

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

