## pbh setup

Set this machine up, or open the home screen where Paperboat runs (also plain pbh)

### Synopsis

Ask what this machine becomes: your own Paperboat, one restored from a backup, or a part of one. The answers go into
/etc/paperboat/paperboat.env. Run it again to go on where you stopped. Where Paperboat runs already it opens the home
screen: what runs, updates, diagnostics, the admin sign-in link and the settings. Needs a terminal and root (it re-runs itself with sudo).

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh setup [flags]
```

### Examples

```
  pbh setup
```

### Options

```
  -h, --help                help for setup
      --proxy-file string   a file with the internet proxy to use (the installer passes the one of its shell)
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

