## pb uninstall

Completely remove Paperboat from this machine

### Synopsis

Completely remove Paperboat from this machine

Remove Paperboat services, binaries, credentials, configuration, and runtime state after exact host and confirmation checks. An Inbox that holds received files is kept, and uninstall names it; an empty Inbox is removed. Inspect retained account resources separately. On Windows, when Paperboat installed Microsoft OpenSSH during pairing, it is kept and one line says so: "Kept OpenSSH (C:\Program Files\OpenSSH): other programs may use it. Remove it from Settings → Apps if you don't need it." (JSON: openssh_kept and openssh_path).

JSON output is supported with --json.

```
pb uninstall [flags]
```

### Examples

```
  pb uninstall
  pb uninstall --confirmation "UNINSTALL PAPERBOAT" --hostname "$(hostname)"
```

### Options

```
      --confirmation string   exact confirmation phrase: UNINSTALL PAPERBOAT
  -h, --help                  help for uninstall
      --hostname string       exact current hostname confirmation
      --json                  print JSON
      --state-root string     additional Paperboat runtime state directory to remove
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

