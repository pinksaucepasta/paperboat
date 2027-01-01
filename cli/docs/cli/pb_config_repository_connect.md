## pb config repository connect

Check and connect an HTTPS, SSH, or local Git repository

### Synopsis

Check, then register an HTTPS, HTTP, SSH URL or absolute local Git path without embedded credentials. The repository is read first: it must have the branch with a commit, and a .paperboat/config-sync.jsonc on it, if present, must be valid. HTTP(S) and local repositories are read anonymously unless --credentials-file gives a profile (required for SSH); that profile is then saved on this machine. --name is what the config files call it; without it, the last part of the address. With --workspace <team> an owner or admin connects it for the team, whose policy can then give it to machines; each machine reads it with its own credentials, so none are saved.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config repository connect <url-or-absolute-path> [flags]
```

### Examples

```
  pb config repository connect https://git.example.com/me/dotfiles.git --name dotfiles
```

### Options

```
      --branch string             Git branch (default "main")
      --credentials-file string   private credential profile used to check the repository and saved on this machine; - for stdin (required for SSH)
  -h, --help                      help for connect
      --json                      print JSON
      --name string               name the config files use (default: the last part of the address)
```

### SEE ALSO

* [pb config repository](pb_config_repository.md)	 - Connect custom Git repositories and manage machine credentials

