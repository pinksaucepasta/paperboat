## pb config repository connect

Check and connect an HTTPS, SSH, or local Git repository

### Synopsis

Check and connect an HTTPS, SSH, or local Git repository

Check, then register an HTTPS, HTTP, SSH URL or absolute local Git path without embedded credentials. The repository is read first: it must have the branch with a commit, and a .paperboat/config-sync.jsonc on it, if present, must be valid. HTTP(S) and local repositories are read anonymously unless --credentials-file gives a profile (required for SSH); that profile is then saved on this machine. Use --name and --branch to select its display name and branch.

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
      --name string               display name
```

### SEE ALSO

* [pb config repository](pb_config_repository.md)	 - Connect custom Git repositories and manage machine credentials

