## pb config repository

Connect custom Git repositories and manage machine credentials

### Synopsis

Connect a Git repository to your account, inspect registered repositories, and configure authentication separately on this machine. Connecting a repository does not select local files; define explicit machine path rules before enabling synchronization.

Global options (--config, --json, --no-customization, --server, --workspace) apply to this command too; see pb(1).

```
pb config repository [flags]
```

### Options

```
  -h, --help   help for repository
```

### SEE ALSO

* [pb config](pb_config.md)	 - Change settings, shortcuts and config sync
* [pb config repository connect](pb_config_repository_connect.md)	 - Check and connect an HTTPS, SSH, or local Git repository
* [pb config repository credentials](pb_config_repository_credentials.md)	 - Store credentials privately on this machine
* [pb config repository list](pb_config_repository_list.md)	 - List connected repositories

