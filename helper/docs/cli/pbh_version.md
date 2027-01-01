## pbh version

Print the pbh version

### Synopsis

Print the pbh version and, in a release build, the source commit it was built from. The release
installer and pbh update report this same line, so an operator can tell which build is running
here before updating it. With --licenses it prints the licences of the open-source software inside pbh.

Global options (--debug, --no-telemetry) apply to this command too; see pbh(1).

```
pbh version [flags]
```

### Examples

```
  pbh version
```

### Options

```
  -h, --help       help for version
      --licenses   print the licences of the open-source software inside pbh
```

### SEE ALSO

* [pbh](pbh.md)	 - Install and manage your own Paperboat on this host

