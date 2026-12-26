## pb uninstall

Completely remove Paperboat from this machine

### Synopsis

Remove Paperboat services, binaries, credentials, configuration, and runtime state. It asks once in a terminal; --yes skips the question (required without a terminal). An Inbox that holds received files is kept, and uninstall names it; an empty Inbox is removed. Inspect retained account resources separately. On Windows, when Paperboat installed Microsoft OpenSSH during pairing, it is kept and one line says so: "Kept OpenSSH (C:\Program Files\OpenSSH): other programs may use it. Remove it from Settings > Apps if you don't need it." (JSON: openssh_kept and openssh_path).

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb uninstall [flags]
```

### Examples

```
  pb uninstall
  pb uninstall --yes
```

### Options

```
  -h, --help                help for uninstall
      --json                print JSON
      --state-root string   additional Paperboat runtime state directory to remove
  -y, --yes                 remove without asking
```

### SEE ALSO

* [pb](pb.md)	 - Your machines, terminals, links and files

